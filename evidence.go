package main

import (
	"database/sql"
	"encoding/json"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Only retain diagnostic fragments from the cause. Even unknown formats can
// contain credentials, DNS answers, URL paths and complete request headers.
var diagnosticFragment = regexp.MustCompile(`(?i)\b(?:dial tcp|dial udp|lookup|no such host|server misbehaving|all DNS requests failed|DNS resolve failed|i/o timeout|context deadline exceeded|connection timed out|connection refused|connection reset by peer|network is unreachable|no route to host|broken pipe|unexpected EOF|TLS handshake timeout|TLS handshake failure|failed to verify certificate|certificate signed by unknown authority|certificate has expired|x509|timeout|EOF)\b`)

func reasonFragments(raw string) string {
	return strings.Join(diagnosticFragment.FindAllString(raw, 6), " … ")
}

var sensitiveLabel = regexp.MustCompile(`(?i)://|[@?&#=\x00-\x1f]|\b(?:bearer|cookie|authorization|password|token|secret)\s*[: ]`)

func safeLabel(s string) string {
	if len(s) > 512 || sensitiveLabel.MatchString(s) {
		return "[redacted]"
	}
	return s
}

func observedIP(s string) string {
	if ip := net.ParseIP(s); ip != nil {
		return ip.String()
	}
	return ""
}

func observedPort(s string) int {
	n, err := strconv.ParseUint(s, 10, 16)
	if err != nil {
		return 0
	}
	return int(n)
}

// Additive side tables: the existing events and correction contracts do not change.
// An absent context row is distinct from an observed zero or an empty chain.
const evidenceSchema = `
CREATE TABLE IF NOT EXISTS event_context(
 id TEXT PRIMARY KEY, captured INTEGER NOT NULL, run TEXT NOT NULL,
 source_port INTEGER, destination_ip TEXT, reported_route TEXT,
 chain TEXT, upload INTEGER, has_download INTEGER NOT NULL, reason TEXT,
 sniff_host TEXT, inbound TEXT, log_level TEXT
);
CREATE TABLE IF NOT EXISTS collection_marks(
 seq INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, run TEXT NOT NULL,
 version TEXT NOT NULL, stream TEXT NOT NULL, state TEXT NOT NULL, records INTEGER NOT NULL, logs_open INTEGER
);
CREATE INDEX IF NOT EXISTS marks_time ON collection_marks(ts);
`

func (s *Store) saveContext(tx *sql.Tx, v Event) error {
	var chain any
	if v.Chain != nil {
		data, err := json.Marshal(v.Chain)
		if err != nil {
			return err
		}
		chain = string(data)
	}
	_, err := tx.Exec(`INSERT INTO event_context
 (id,captured,run,source_port,destination_ip,reported_route,chain,upload,has_download,reason,sniff_host,inbound,log_level)
 VALUES(?,?,?,NULLIF(?,0),NULLIF(?,''),NULLIF(?,''),?,?,?,NULLIF(?,''),NULLIF(?,''),NULLIF(?,''),NULLIF(?,''))
 ON CONFLICT(id) DO UPDATE SET
 upload=CASE WHEN upload IS NULL OR excluded.upload>upload THEN excluded.upload ELSE upload END,
 has_download=MAX(has_download,excluded.has_download),
 chain=COALESCE(chain,excluded.chain),
 destination_ip=COALESCE(destination_ip,excluded.destination_ip),
 source_port=COALESCE(source_port,excluded.source_port),
 sniff_host=COALESCE(sniff_host,excluded.sniff_host),
 inbound=COALESCE(inbound,excluded.inbound)
 WHERE (excluded.upload IS NOT NULL AND (upload IS NULL OR excluded.upload>upload))
 OR excluded.has_download>has_download OR (chain IS NULL AND excluded.chain IS NOT NULL)
 OR (destination_ip IS NULL AND excluded.destination_ip IS NOT NULL)
 OR (source_port IS NULL AND excluded.source_port IS NOT NULL)
 OR (sniff_host IS NULL AND excluded.sniff_host IS NOT NULL)
 OR (inbound IS NULL AND excluded.inbound IS NOT NULL)`,
		v.ID, v.Time, s.run, v.SourcePort, v.DestinationIP, v.ReportedRoute, chain, v.Upload, v.HasDownload, v.Reason, v.SniffHost, v.Inbound, v.LogLevel)
	return err
}

// Marks use the existing stream callbacks, never a new timer or a controller
// request. Frame and event writes commit together, including empty snapshots.
type collectionMark struct {
	Previous, WaitMS, ParseUS int64
	Bytes                     int
	LogsOpen                  *bool
	At                        int64
	Stream, State             string
	Records                   int
}

func (s *Store) writeMark(tx *sql.Tx, m collectionMark) error {
	// If both streams stay down there are no frames to drive normal pruning.
	if m.State == "connect_failed" || m.State == "disconnected" {
		if _, err := tx.Exec("DELETE FROM collection_marks WHERE ts<?", m.At-7*86400); err != nil {
			return err
		}
	}
	if err := recordSamplingHour(tx, m); err != nil {
		return err
	}
	if m.State != "frame" && m.State != "unparsed" && m.State != "detail_omitted" {
		if _, err := tx.Exec(`INSERT INTO history_changes(ts,run,version,stream,state,records,wait_ms,previous_ts)
    VALUES(?,?,?,?,?,?,NULLIF(?,0),NULLIF(?,0))`, m.At, s.run, version, m.Stream, m.State, m.Records, m.WaitMS, m.Previous); err != nil {
			return err
		}
	}
	_, err := tx.Exec("INSERT INTO collection_marks(ts,run,version,stream,state,records,logs_open) VALUES(?,?,?,?,?,?,?)",
		m.At, s.run, version, m.Stream, m.State, m.Records, m.LogsOpen)
	return err
}

func (a *App) mark(stream, state string) {
	if err := a.store.record(collectionMark{At: time.Now().Unix(), Stream: stream, State: state}, nil); err != nil {
		a.health("storage", false, "采集状态写入失败")
	}
}
