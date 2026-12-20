package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	_ "modernc.org/sqlite"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

type Event struct {
	SourcePort                                       int
	DestinationIP, ReportedRoute, SniffHost, Inbound string
	LogLevel                                         string
	Reason                                           string `json:"-"`
	Upload                                           *int64
	HasDownload                                      bool
	Chain                                            []string `json:"-"`
	ID, Domain, Source, Route, Rule, Kind, Error     string
	Time                                             int64
	Network, Node                                    string
	Port                                             int
	Download                                         int64
	StartedAt                                        int64
}
type Row struct {
	HandledReason  string         `json:"handledReason"`
	ProxyEvidence  *ProxyEvidence `json:"proxyEvidence,omitempty"`
	RecommendProxy bool           `json:"recommendProxy"`
	Auto           *AutoProbe     `json:"auto,omitempty"`
	Handled        bool           `json:"handled"`
	HandledAt      int64          `json:"handledAt"`
	ErrorRevision  int64          `json:"errorRevision"`
	NewErrors      int64          `json:"newErrors"`
	Domain         string         `json:"domain"`
	Seen           int64          `json:"seen"`
	Connections    int            `json:"connections"`
	Errors         int            `json:"errors"`
	DirectErrors   int            `json:"directErrors"`
	Sources        string         `json:"sources"`
	Routes         string         `json:"routes"`
	Rules          string         `json:"rules"`
	Advice         string         `json:"advice"`
	Priority       int            `json:"priority"`
}
type Probe struct {
	Samples    int    `json:"samples"`
	BatchState string `json:"batchState,omitempty"`
	Time       int64  `json:"time"`
	Batch      string `json:"batch"`
	Domain     string `json:"domain"`
	Route      string `json:"route"`
	Node       string `json:"node"`
	Status     string `json:"status"`
	Delay      int    `json:"delay"`
}
type Store struct {
	historyState
	missed    collectionMark
	run       string
	db        *sql.DB
	mu        sync.Mutex
	lastPrune int64
}

func openStore(path string) (*Store, error) {
	abs, e := filepath.Abs(path)
	if e != nil {
		return nil, e
	}
	u := url.URL{Scheme: "file", Path: abs}
	if free, err := volumeFree(abs); err != nil || free < pauseReserve {
		return nil, errPaused
	}
	db, e := sql.Open("sqlite", u.String())
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	_, e = db.Exec(`PRAGMA journal_mode=WAL; PRAGMA busy_timeout=5000;
 CREATE TABLE IF NOT EXISTS events (id TEXT PRIMARY KEY, domain TEXT NOT NULL, source TEXT, route TEXT, rule TEXT, kind TEXT, error TEXT, ts INTEGER);
 CREATE INDEX IF NOT EXISTS events_time ON events(ts);
 CREATE INDEX IF NOT EXISTS events_domain ON events(domain,ts);
 CREATE TABLE IF NOT EXISTS probes (ts INTEGER, batch TEXT, domain TEXT, route TEXT, node TEXT, status TEXT, delay INTEGER);
 CREATE INDEX IF NOT EXISTS probes_domain ON probes(domain,ts);
 CREATE TABLE IF NOT EXISTS probe_batches(batch TEXT PRIMARY KEY,domain TEXT NOT NULL,samples INTEGER NOT NULL,state TEXT NOT NULL,started INTEGER NOT NULL,finished INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS domain_handling (
   domain TEXT PRIMARY KEY, error_revision INTEGER NOT NULL DEFAULT 0,
   handled_revision INTEGER, handled_at INTEGER NOT NULL DEFAULT 0
 );
 CREATE TABLE IF NOT EXISTS auto_recent_errors(event_id TEXT PRIMARY KEY, domain TEXT NOT NULL, ts INTEGER NOT NULL, revision INTEGER NOT NULL);
 CREATE INDEX IF NOT EXISTS auto_recent_domain ON auto_recent_errors(domain,ts);
 CREATE TABLE IF NOT EXISTS auto_probes(domain TEXT PRIMARY KEY, started INTEGER NOT NULL, finished INTEGER NOT NULL DEFAULT 0, state TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '');
 INSERT OR IGNORE INTO domain_handling(domain,error_revision)
 SELECT domain,COUNT(*) FROM events WHERE kind='error' AND domain<>'' GROUP BY domain;`)
	if e != nil {
		db.Close()
		return nil, e
	}
	if e = migrateHandling(db); e != nil {
		db.Close()
		return nil, e
	}
	if _, e = db.Exec(evidenceSchema); e != nil {
		db.Close()
		return nil, e
	}
	s := &Store{db: db, run: randomID()}
	if e = s.initHistory(abs); e != nil {
		db.Close()
		return nil, e
	}
	if e = s.initCorrection(); e != nil {
		db.Close()
		return nil, e
	}
	if e = s.resumeLegacyVerification(time.Now().Unix()); e != nil {
		db.Close()
		return nil, e
	}
	if e = s.initBulk(); e != nil {
		db.Close()
		return nil, e
	}
	return s, nil
}
func (s *Store) put(events []Event) error {
	return s.record(collectionMark{}, events)
}

func (s *Store) saveEvents(tx *sql.Tx, events []Event, added []bool) error {
	var e error
	for i, v := range events {
		result, err := tx.Exec(`INSERT INTO events VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(id) DO NOTHING`, v.ID, v.Domain, v.Source, v.Route, v.Rule, v.Kind, v.Error, v.Time)
		if err != nil {
			return err
		}
		inserted, err := result.RowsAffected()
		if err != nil {
			return err
		}
		added[i] = inserted > 0
		if v.Kind == "connection" || (v.Network != "" && v.Port > 0) {
			if _, e = tx.Exec(`INSERT INTO event_transport(id,network,port,node,download,seen,started) VALUES(?,?,?,?,?,?,?)
 ON CONFLICT(id) DO UPDATE SET download=MAX(download,excluded.download),seen=MAX(seen,excluded.seen),
 started=CASE WHEN started=0 THEN excluded.started ELSE started END,
 node=COALESCE(NULLIF(node,''),excluded.node),
 network=COALESCE(NULLIF(network,''),excluded.network),port=COALESCE(NULLIF(port,0),excluded.port)`, v.ID, v.Network, v.Port, v.Node, v.Download, v.Time, v.StartedAt); e != nil {
				return e
			}
		}
		if err = s.saveContext(tx, v); err != nil {
			return err
		}
		if inserted > 0 && v.Kind == "error" && v.Domain != "" {
			if _, e = tx.Exec(`INSERT INTO domain_handling(domain,error_revision) VALUES(?,1)
            ON CONFLICT(domain) DO UPDATE SET error_revision=error_revision+1`, v.Domain); e != nil {
				return e
			}

			var known bool
			if e = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM handled_errors WHERE domain=? AND route=? AND error=?)`, v.Domain, v.Route, v.Error).Scan(&known); e != nil {
				return e
			}
			if known {
				// Advance only a still-handled watermark. Never hide a domain reopened by a different error.
				if _, e = tx.Exec(`UPDATE domain_handling SET handled_revision=error_revision WHERE domain=? AND handled_revision=error_revision-1`, v.Domain); e != nil {
					return e
				}
			} else if _, e = tx.Exec(`INSERT INTO auto_recent_errors SELECT ?,?,?,error_revision FROM domain_handling WHERE domain=?`, v.ID, v.Domain, v.Time, v.Domain); e != nil {
				return e
			}
		}
	}
	return nil
}

func (s *Store) record(mark collectionMark, events []Event) (err error) {
	started := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	failure := "write_failed"
	// If a transaction fails, keep one bounded outage marker until a commit succeeds.
	defer func() {
		if err != nil && mark.At != 0 {
			if s.missed.Records == 0 {
				s.missed = collectionMark{At: mark.At, Stream: "storage", State: failure}
			}
			s.missed.Records++
		}
	}()
	available, e := s.free()
	if e != nil || available < pauseReserve {
		failure = "critical_disk"
		if e != nil {
			failure = "space_unknown"
		}
		return errPaused
	}
	tx, e := s.db.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	used, e := usedBytes(tx)
	if e != nil {
		return e
	}
	if s.missed.Records > 0 {
		if err = s.writeMark(tx, s.missed); err != nil {
			return err
		}
		if err = s.writeMark(tx, collectionMark{At: mark.At, Stream: "storage", State: "recovered", Previous: s.missed.At}); err != nil {
			return err
		}
	}
	if mark.At != 0 {
		if err = s.writeMark(tx, mark); err != nil {
			return err
		}
	}
	mode := "full"
	if available < detailReserve {
		mode = "low_disk"
	} else if used >= s.budget {
		mode = "budget"
	}
	added := make([]bool, len(events))
	if mode == "full" && len(events) > 0 {
		if _, e = tx.Exec("SAVEPOINT detail"); e != nil {
			return e
		}
		if e = s.saveEvents(tx, events, added); e != nil {
			return e
		}
		used, e = usedBytes(tx)
		if e != nil {
			return e
		}
		if used > s.budget {
			if _, e = tx.Exec("ROLLBACK TO detail"); e != nil {
				return e
			}
			mode = "budget"
			used, e = usedBytes(tx)
			if e != nil {
				return e
			}
		}
		if _, e = tx.Exec("RELEASE detail"); e != nil {
			return e
		}
	}
	if e = recordHours(tx, events, added, mode == "full"); e != nil {
		return e
	}
	if mark.At != 0 {
		if mode != s.mode {
			if e = s.writeMark(tx, collectionMark{At: mark.At, Stream: "storage", State: mode}); e != nil {
				return e
			}
		}
		if mark.Stream == "connections" && mark.State == "frame" && s.lastFrame > 0 && mark.At-s.lastFrame > 10 {
			if e = s.writeMark(tx, collectionMark{At: mark.At, Stream: mark.Stream, State: "snapshot_gap", Previous: s.lastFrame}); e != nil {
				return e
			}
		}
		omitted := 0
		if mode != "full" {
			omitted = len(events)
			if omitted > 0 {
				if err = s.writeMark(tx, collectionMark{At: mark.At, Stream: "storage", State: "detail_omitted", Records: omitted}); err != nil {
					return err
				}
			}
		}
		if e = s.recordMinute(tx, mark, mode, available, used, omitted, started); e != nil {
			return e
		}
	}
	now := time.Now().Unix()
	prune := now-s.lastPrune > 3600 && (len(events) > 0 || mark.State == "frame")
	if prune {
		if _, e = tx.Exec(`DELETE FROM auto_recent_errors WHERE ts<?`, now-600); e != nil {
			return e
		}
		if _, e = tx.Exec(`DELETE FROM events WHERE ts<?`, now-7*86400); e != nil {
			return e
		}
		if _, e = tx.Exec(`DELETE FROM probe_log WHERE started<?`, now-7*86400); e != nil {
			return e
		}
		if _, e = tx.Exec(`DELETE FROM probes WHERE ts<?`, now-7*86400); e != nil {
			return e
		}
		if _, e = tx.Exec(`DELETE FROM event_transport WHERE id NOT IN (SELECT id FROM events)`); e != nil {
			return e
		}
		if _, e = tx.Exec(`DELETE FROM event_context WHERE id NOT IN (SELECT id FROM events)`); e != nil {
			return e
		}
		if _, e = tx.Exec(`DELETE FROM history_minutes WHERE minute<?`, now-30*86400); e != nil {
			return e
		}
		if _, e = tx.Exec(`DELETE FROM history_changes WHERE ts<?`, now-90*86400); e != nil {
			return e
		}
		if _, e = tx.Exec(`DELETE FROM collection_marks WHERE ts<?`, now-7*86400); e != nil {
			return e
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	if prune {
		s.lastPrune = now
	}
	if mark.At != 0 {
		s.mode = mode
		s.lastMinute = mark.At / 60 * 60
		if mark.Stream == "connections" && mark.State == "frame" {
			s.lastFrame = mark.At
		}
	}
	s.missed = collectionMark{}
	return nil
}
func (s *Store) probes(domain string) ([]Probe, error) {
	rows, e := s.db.Query(`SELECT p.ts,p.batch,p.domain,p.route,p.node,p.status,p.delay,COALESCE(b.samples,3),COALESCE(b.state,'') FROM probes p LEFT JOIN probe_batches b ON b.batch=p.batch WHERE p.domain=? AND p.ts>? ORDER BY p.ts DESC,p.rowid DESC LIMIT 90`, domain, time.Now().Unix()-86400)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	result := []Probe{}
	for rows.Next() {
		var p Probe
		if e = rows.Scan(&p.Time, &p.Batch, &p.Domain, &p.Route, &p.Node, &p.Status, &p.Delay, &p.Samples, &p.BatchState); e != nil {
			return nil, e
		}
		result = append(result, p)
	}
	return result, rows.Err()
}
func advice(directErrors int, probes []Probe) (string, int) {
	b, n, complete, _ := latestProbeBatch(probes)
	d := b["DIRECT"]
	if complete {
		allFail, allOK := true, true
		sumD := 0
		for _, p := range d {
			allFail = allFail && p.Status == "failed"
			allOK = allOK && p.Status == "reachable"
			sumD += p.Delay
		}
		for _, route := range []string{"JP", "HK"} {
			ps := b[route]
			ok := len(ps) == n
			sumP := 0
			node := ""
			for _, p := range ps {
				ok = ok && p.Status == "reachable"
				sumP += p.Delay
				if node != "" && node != p.Node {
					ok = false
				}
				node = p.Node
			}
			if ok && allFail {
				return fmt.Sprintf("建议检查代理规则：直连 %d 次失败，%s %d 次收到响应（需业务验证）", n, route, n), 3
			}
			if ok && allOK && sumD > sumP*3 && sumD-sumP > n*1000 {
				return "可考虑代理：直连重复明显更慢，" + route + " 更快（仅 HEAD 探测）", 2
			}
		}
		if allOK {
			return "直连可收到响应，暂不建议仅凭连接记录改规则", 0
		}
		if allFail {
			return "直连探测失败；代理尚无稳定成功证据，暂不判定", 1
		}
	}
	if directErrors >= 3 {
		return "直连多次报错，建议三路复测；尚不能认定需要代理", 2
	}
	if directErrors > 0 {
		return "出现直连错误，继续观察或手动复测", 1
	}
	return "观察中 · 尚无足够证据建议改规则", 0
}

var errHandlingConflict = errors.New("该域名已有新错误，请刷新后重新确认处理")
var errDomainNotObserved = errors.New("最近24小时未观察到该域名")

func (s *Store) setHandled(domain string, expected int64, handled bool, reason string) error {
	reason = strings.TrimSpace(reason)
	if handled && !validHandlingReason(reason) {
		return errHandlingReason
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists bool
	if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE domain=? AND ts>?)`, domain, time.Now().Unix()-86400).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return errDomainNotObserved
	}
	if _, err = tx.Exec(`INSERT OR IGNORE INTO domain_handling(domain,error_revision) VALUES(?,0)`, domain); err != nil {
		return err
	}
	var revision int64
	if err = tx.QueryRow(`SELECT error_revision FROM domain_handling WHERE domain=?`, domain).Scan(&revision); err != nil {
		return err
	}
	if revision != expected {
		return errHandlingConflict
	}

	if _, err = tx.Exec(`DELETE FROM handled_errors WHERE domain=?`, domain); err != nil {
		return err
	}
	if handled {
		if _, err = tx.Exec(`INSERT INTO handled_errors SELECT DISTINCT domain,COALESCE(route,''),COALESCE(error,'') FROM events WHERE domain=? AND kind='error' AND ts>?`, domain, time.Now().Unix()-86400); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE domain_handling SET handled_revision=error_revision,handled_at=?,handled_reason=? WHERE domain=?`, time.Now().Unix(), reason, domain)
	} else {
		_, err = tx.Exec(`UPDATE domain_handling SET handled_revision=NULL,handled_at=0,handled_reason='' WHERE domain=?`, domain)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) summary() ([]Row, int, error) { return s.summaryFor("active") }
func (s *Store) summaryFor(view string) ([]Row, int, error) {
	predicate := "(h.handled_revision IS NULL OR h.handled_revision<>h.error_revision)"
	having := "SUM(e.kind='error')>0"
	switch view {
	case "active":
	case "handled":
		having = "1=1"
		predicate = "h.handled_revision=h.error_revision"
	case "all":
		having = "1=1"
		predicate = "1=1"
	default:
		return nil, 0, errors.New("无效清单视图")
	}
	rows, e := s.db.Query(`SELECT e.domain,MAX(e.ts),SUM(e.kind='connection'),SUM(e.kind='error'),SUM(e.kind='error' AND e.route='DIRECT'),GROUP_CONCAT(DISTINCT e.source),GROUP_CONCAT(DISTINCT e.route),GROUP_CONCAT(DISTINCT e.rule),
    COALESCE(h.error_revision,0),COALESCE(h.handled_revision=h.error_revision,0),COALESCE(h.handled_at,0),
    CASE WHEN h.handled_revision IS NOT NULL THEN h.error_revision-h.handled_revision ELSE 0 END,COALESCE(h.handled_reason,'')
    FROM events e LEFT JOIN domain_handling h ON h.domain=e.domain
    WHERE e.ts>? AND e.domain<>'' AND `+predicate+`
    GROUP BY e.domain HAVING `+having+` ORDER BY SUM(e.kind='error') DESC,MAX(e.ts) DESC LIMIT 300`, time.Now().Unix()-86400)
	if e != nil {
		return nil, 0, e
	}
	result := []Row{}
	for rows.Next() {
		var r Row
		if e = rows.Scan(&r.Domain, &r.Seen, &r.Connections, &r.Errors, &r.DirectErrors, &r.Sources, &r.Routes, &r.Rules, &r.ErrorRevision, &r.Handled, &r.HandledAt, &r.NewErrors, &r.HandledReason); e != nil {
			rows.Close()
			return nil, 0, e
		}
		result = append(result, r)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return nil, 0, e
	}
	for i := range result {
		ps, e := s.probes(result[i].Domain)
		if e != nil {
			return nil, 0, e
		}
		result[i].Auto, e = s.autoProbe(result[i].Domain)
		if e != nil {
			return nil, 0, e
		}
		result[i].Advice, result[i].Priority = advice(result[i].DirectErrors, ps)
		result[i].ProxyEvidence = proxyEvidence(ps)
		if result[i].ProxyEvidence != nil {
			result[i].RecommendProxy = strings.Contains(","+result[i].Routes+",", ",DIRECT,")
			result[i].Advice = fmt.Sprintf("直连 %d/%d 次失败；%s 各 %d/%d 次可达。仅为 HTTPS HEAD 结果，需验证实际业务。", result[i].ProxyEvidence.Samples, result[i].ProxyEvidence.Samples, strings.Join(result[i].ProxyEvidence.Routes, "、"), result[i].ProxyEvidence.Samples, result[i].ProxyEvidence.Samples)
			if result[i].RecommendProxy {
				result[i].Priority = 3
			} else {
				result[i].Advice += " 当前已走代理，无需重复添加代理规则。"
				result[i].Priority = 1
			}
			if result[i].Errors == 0 {
				result[i].Priority = 0
			}
			continue
		}
		if !strings.Contains(","+result[i].Routes+",", ",DIRECT,") {
			if result[i].Priority >= 2 && len(ps) > 0 {
				result[i].Advice = "当前已走代理；复测差异不意味着还需添加代理规则"
				result[i].Priority = 0
			} else if result[i].Errors > 0 {
				result[i].Advice = "代理连接出现错误，建议检查当前节点或站点状态"
				result[i].Priority = 1
			}
		}
		// Probe differences alone are reference evidence, not a real connection error.
		if result[i].Errors == 0 {
			result[i].Priority = 0
		}
	}
	var unknown int
	e = s.db.QueryRow(`SELECT COUNT(*) FROM events WHERE ts>? AND domain=''`, time.Now().Unix()-86400).Scan(&unknown)
	return result, unknown, e
}
func domainName(s string) string {
	s = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), "."))
	if len(s) > 253 || !strings.Contains(s, ".") || net.ParseIP(s) != nil {
		return ""
	}
	for _, label := range strings.Split(s, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return ""
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return ""
			}
		}
	}
	return s
}
func errorClass(raw string) string {
	t := strings.ToLower(raw)
	// Match diagnostic words, not substrings of hostnames repeated in the cause.
	words := make(map[string]bool)
	for _, word := range strings.Fields(t) {
		words[strings.Trim(word, ":,;()[]")] = true
	}
	switch {
	case words["certificate"] || words["x509"]:
		return "TLS 证书错误"
	case words["resolve"] || words["resolving"] || words["lookup"] || words["dns"] || strings.Contains(t, "no such host") || strings.Contains(t, "server misbehaving"):
		return "DNS 解析错误"
	case words["timeout"] || words["deadline"]:
		return "连接超时"
	case words["refused"]:
		return "连接被拒绝"
	case words["reset"]:
		return "连接被重置"
	default:
		return "连接失败（未分类）"
	}
}

var logLine = regexp.MustCompile(`\[(TCP|UDP)\]\s+dial\s+(.+?)\s+\(match\s+(.+?)\)\s+(\S+)\s+-->\s+(\S+)\s+error:([\s\S]*)$`)

func parseLog(data []byte, id string, now int64) (Event, bool) {
	var l struct {
		Type    string `json:"type"`
		Payload string `json:"payload"`
	}
	if json.Unmarshal(data, &l) != nil || !(l.Type == "warning" || l.Type == "error") {
		return Event{}, false
	}
	m := logLine.FindStringSubmatch(l.Payload)
	if m == nil {
		return Event{}, false
	}
	host, targetPort, e := net.SplitHostPort(m[5])
	if e != nil {
		return Event{}, false
	}
	source, port, err := net.SplitHostPort(m[4])
	// URLTest dials the selected adapter directly, outside tunnel warning logs.
	// Only tunnel failures with a real source are user errors; never pause collection.
	ip := net.ParseIP(source)
	if err != nil || ip == nil || ip.IsUnspecified() || port == "0" || port == "" {
		return Event{}, false
	}
	route := strings.TrimSpace(m[2])
	if route != "DIRECT" && route != "JP" && route != "HK" {
		route = "OTHER"
	}
	destinationPort := observedPort(targetPort)
	return Event{ID: id, Domain: domainName(host), Source: ip.String(), Route: route,
		SourcePort: observedPort(port), DestinationIP: observedIP(host),
		ReportedRoute: safeLabel(strings.TrimSpace(m[2])), LogLevel: l.Type,
		Rule: safeLabel(m[3]), Reason: reasonFragments(m[6]), Kind: "error", Error: errorClass(m[6]),
		Time: now, Network: strings.ToLower(m[1]), Port: destinationPort}, true
}
func snapshot(data []byte, now int64) ([]Event, error) {
	var snap struct {
		Connections []struct {
			ID       string `json:"id"`
			Metadata struct {
				Host            string          `json:"host"`
				SourcePort      json.RawMessage `json:"sourcePort"`
				DestinationIP   string          `json:"destinationIP"`
				Inbound         string          `json:"inboundName"`
				SourceIP        string          `json:"sourceIP"`
				SniffHost       string          `json:"sniffHost"`
				Network         string          `json:"network"`
				DestinationPort json.RawMessage `json:"destinationPort"`
			} `json:"metadata"`
			Download    *int64    `json:"download"`
			Upload      *int64    `json:"upload"`
			Start       time.Time `json:"start"`
			Chains      []string  `json:"chains"`
			Rule        string    `json:"rule"`
			RulePayload string    `json:"rulePayload"`
		} `json:"connections"`
	}
	if e := json.Unmarshal(data, &snap); e != nil {
		return nil, e
	}
	if snap.Connections == nil {
		return nil, errors.New("missing connections")
	}
	out := []Event{}
	var partial error
	for _, c := range snap.Connections {
		if c.ID == "" || safeLabel(c.ID) != c.ID {
			partial = errors.New("invalid connection id")
			continue
		}
		route := "OTHER"
		for _, v := range c.Chains {
			if v == "DIRECT" || v == "JP" || v == "HK" {
				route = v
			}
		}
		host := c.Metadata.Host
		if host == "" {
			host = c.Metadata.SniffHost
		}
		port := observedPort(strings.Trim(string(c.Metadata.DestinationPort), `"`))
		for i, hop := range c.Chains {
			c.Chains[i] = safeLabel(hop)
		}
		var download int64
		if c.Download != nil && *c.Download >= 0 {
			download = *c.Download
		} else {
			c.Download = nil
		}
		if c.Upload != nil && *c.Upload < 0 {
			c.Upload = nil
		}
		dst := observedIP(c.Metadata.DestinationIP)
		if dst == "" {
			dst = observedIP(c.Metadata.Host)
		}
		node := ""
		if len(c.Chains) > 0 {
			node = c.Chains[0]
		}
		started := int64(0)
		if !c.Start.IsZero() {
			started = c.Start.Unix()
		}
		out = append(out, Event{
			ID: "conn:" + c.ID, Domain: domainName(host), Source: observedIP(c.Metadata.SourceIP),
			SourcePort: observedPort(strings.Trim(string(c.Metadata.SourcePort), `"`)), DestinationIP: dst,
			SniffHost: domainName(c.Metadata.SniffHost), Inbound: safeLabel(c.Metadata.Inbound),
			Route: route, Rule: safeLabel(fmt.Sprintf("%s/%s", c.Rule, c.RulePayload)),
			Kind: "connection", Time: now, Network: safeLabel(strings.ToLower(c.Metadata.Network)), Port: port,
			Node: node, Chain: c.Chains, Upload: c.Upload, Download: download, HasDownload: c.Download != nil, StartedAt: started,
		})
	}
	return out, partial
}
