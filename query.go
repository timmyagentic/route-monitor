package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// This entry point must run before main loads credentials, opens a writable
// store, starts recovery, or contacts a controller.
type queryOptions struct {
	op, database, id, stream, window, bucket string
	start, end                               int64
	limit, offset                            int
	filters                                  map[string]string
	group                                    []string
}

type object = map[string]any

var dimensions = []string{"kind", "device", "domain", "route", "node", "rule", "network", "port", "error", "destination_ip", "hop"}
var operations = []string{"capabilities", "health", "coverage", "events", "connections", "errors", "evidence", "timeline", "runtime", "storage", "rollups"}

func parseTime(s string) (int64, error) {
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil || t.Nanosecond() != 0 {
		return 0, errors.New("expected whole seconds")
	}
	return t.Unix(), nil
}

func parseQuery(args []string, now int64) (queryOptions, bool) {
	q := queryOptions{filters: make(map[string]string)}
	if len(args) == 0 || !slices.Contains(operations, args[0]) {
		return q, false
	}
	q.op = args[0]
	f := flag.NewFlagSet("query", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&q.database, "database", "", "")
	f.StringVar(&q.bucket, "bucket", "", "")
	f.StringVar(&q.window, "window", "first", "")
	f.StringVar(&q.id, "id", "", "")
	f.StringVar(&q.stream, "stream", "", "")
	f.IntVar(&q.limit, "limit", 100, "")
	f.IntVar(&q.offset, "offset", 0, "")
	start := f.String("start", "", "")
	end := f.String("end", "", "")
	since := f.String("since", "", "")
	group := f.String("group-by", "", "")
	for _, d := range dimensions {
		f.Func(d, "", func(v string) error {
			if v == "" || safeLabel(v) != v || q.filters[d] != "" {
				return flag.ErrHelp
			}
			q.filters[d] = v
			return nil
		})
	}
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || q.limit < 1 || q.limit > 500 || q.offset < 0 || q.offset > 1_000_000_000 {
		return q, false
	}
	badFlag := false
	f.Visit(func(v *flag.Flag) {
		if !slices.Contains(dimensions, v.Name) && v.Value.String() == "" {
			badFlag = true
		}
	})
	if badFlag {
		return q, false
	}
	if q.bucket != "" && q.op != "rollups" {
		return q, false
	}
	switch q.op {
	case "capabilities":
		return q, f.NFlag() == 0
	case "health", "storage", "evidence":
		extra := false
		f.Visit(func(v *flag.Flag) {
			if v.Name != "database" && !(q.op == "evidence" && v.Name == "id") {
				extra = true
			}
		})
		return q, !extra && (q.op != "evidence" || (q.id != "" && safeLabel(q.id) == q.id))
	case "rollups":
		if q.bucket == "" {
			q.bucket = "hour"
		}
		if !slices.Contains([]string{"hour", "day"}, q.bucket) || q.window != "first" || q.stream != "" || *group != "" {
			return q, false
		}
		for key := range q.filters {
			if key != "kind" && key != "route" && key != "error" {
				return q, false
			}
		}
	case "coverage", "timeline", "runtime":
		if q.op == "runtime" && q.stream != "" {
			return q, false
		}
		if q.window != "first" {
			return q, false
		}
		if len(q.filters) != 0 || *group != "" || !slices.Contains([]string{"", "connections", "logs", "service", "storage"}, q.stream) {
			return q, false
		}
	default:
		if q.stream != "" || (q.window != "first" && q.window != "overlap") {
			return q, false
		}
	}
	if p, ok := q.filters["port"]; ok && observedPort(p) == 0 {
		return q, false
	}
	if k, ok := q.filters["kind"]; ok && k != "error" && k != "connection" && !(q.op == "rollups" && k == "sampling" && len(q.filters) == 1) {
		return q, false
	}
	if q.id != "" || *since != "" && *start != "" {
		return q, false
	}
	q.end = now + 1
	var err error
	if *end != "" {
		q.end, err = parseTime(*end)
		if err != nil {
			return q, false
		}
	}
	q.start = q.end - 86400
	if *start != "" {
		q.start, err = parseTime(*start)
		if err != nil {
			return q, false
		}
	}
	if *since != "" {
		d := *since
		if strings.HasSuffix(d, "d") {
			n, e := strconv.Atoi(strings.TrimSuffix(d, "d"))
			if e != nil || n < 1 || n > 3650 {
				return q, false
			}
			d = strconv.Itoa(24*n) + "h"
		}
		span, e := time.ParseDuration(d)
		if e != nil || span <= 0 || span%time.Second != 0 {
			return q, false
		}
		q.start = q.end - int64(span/time.Second)
	}
	if q.start < 0 || q.end <= q.start {
		return q, false
	}
	if q.op == "connections" || q.op == "errors" {
		if q.filters["kind"] != "" {
			return q, false
		}
		q.filters["kind"] = strings.TrimSuffix(q.op, "s")
	}
	if *group != "" {
		for _, key := range strings.Split(*group, ",") {
			if !slices.Contains(dimensions, key) || key == "hop" || slices.Contains(q.group, key) {
				return q, false
			}
			q.group = append(q.group, key)
		}
	}
	return q, true
}

func runQuery(args []string, out io.Writer) int {
	now := time.Now().Unix()
	q, ok := parseQuery(args, now)
	result := object{"read_only": true, "schema_version": 1, "operation": q.op, "version": version, "generated_at": now, "ok": false}
	encode := func(code string) int {
		result["ok"] = code == ""
		if code != "" {
			result["error"] = code
		}
		if json.NewEncoder(out).Encode(result) != nil || code != "" {
			return 1
		}
		return 0
	}
	if !ok {
		return encode("invalid_query")
	}
	if q.op == "capabilities" {
		result["data"] = object{"operations": operations, "filters": dimensions, "max_limit": 500, "time_unit": "unix_seconds", "retention_days": 7, "runtime_days": 30, "timeline_days": 90, "rollup_buckets": []string{"hour", "day"}, "read_only": true, "group_by_except": "hop", "windows": []string{"first", "overlap"}}
		return encode("")
	}
	if q.database == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return encode("no_home")
		}
		q.database = filepath.Join(home, "Library", "Application Support", "RouteMonitor", "history.db")
	}
	info, err := os.Stat(q.database)
	if err != nil || !info.Mode().IsRegular() {
		return encode("database_unavailable")
	}
	db, stable, err := openQueryDB(q.database, info)
	if err != nil {
		return encode("database_unavailable")
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("PRAGMA query_only=ON; PRAGMA busy_timeout=2000"); err != nil {
		return encode("database_unavailable")
	}
	tx, err := db.Begin()
	if err != nil {
		return encode("database_unavailable")
	}
	defer tx.Rollback()
	if err = queryHistory(tx, q, now, result); err != nil || !stable() {
		result = object{"operation": q.op, "schema_version": 1, "version": version, "generated_at": now}
		return encode("history_unavailable")
	}
	return encode("")
}

// SQLite can create WAL sidecars even in mode=ro. Use normal locking and
// WAL visibility for live stores. With no journal, read an unchanged file
// without sidecars and discard the result if a writer appears during the read.
func openQueryDB(path string, info os.FileInfo) (*sql.DB, func() bool, error) {
	absent := func(s string) bool { _, err := os.Stat(path + s); return os.IsNotExist(err) }
	if !absent("-wal") {
		if absent("-shm") {
			return nil, nil, errors.New("incomplete WAL pair")
		}
		db, err := openReadOnly(path)
		return db, func() bool { return true }, err
	}
	if !absent("-journal") {
		return nil, nil, errors.New("rollback journal present")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, nil, err
	}
	u := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro&immutable=1"}
	db, err := sql.Open("sqlite", u.String())
	stable := func() bool {
		after, err := os.Stat(path)
		return err == nil && os.SameFile(info, after) && info.Size() == after.Size() && info.ModTime() == after.ModTime() && absent("-wal") && absent("-journal")
	}
	return db, stable, err
}

// Scan only SELECT lists constructed below. No SQL or column expressions
// supplied by the caller are passed to SQLite.
func selectObjects(tx *sql.Tx, stmt string, args ...any) ([]object, error) {
	rows, err := tx.Query(stmt, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	items := []object{}
	values := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range values {
		ptrs[i] = &values[i]
	}
	for rows.Next() {
		if err = rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := object{}
		for i, k := range cols {
			row[k] = values[i]
			if s, ok := values[i].(string); ok {
				switch k {
				case "chain":
					var chain []string
					if err = json.Unmarshal([]byte(s), &chain); err != nil {
						return nil, err
					}
					for i, hop := range chain {
						chain[i] = safeLabel(hop)
					}
					row[k] = chain
				case "node", "rule", "reported_route", "inbound", "device", "network":
					row[k] = safeLabel(s)
				}
			}
		}
		items = append(items, row)
	}
	return items, rows.Err()
}

func queryHistory(tx *sql.Tx, q queryOptions, now int64, out object) error {
	var tables int
	if err := tx.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('event_context','collection_marks')").Scan(&tables); err != nil {
		return err
	}
	modern := tables == 2
	var history bool
	if err := tx.QueryRow("SELECT count(*)=4 FROM sqlite_master WHERE type='table' AND name IN ('history_hours','history_minutes','history_changes','sampling_hours')").Scan(&history); err != nil {
		return err
	}
	var earliest, latest *int64
	if err := tx.QueryRow("SELECT min(ts),max(ts) FROM events").Scan(&earliest, &latest); err != nil {
		return err
	}
	out["provenance"] = object{"source": "history.db", "first_retained_event": earliest, "last_retained_event": latest, "context_schema": modern, "history_schema": history}
	out["limitations"] = []string{"snapshots_may_miss_short_connections", "no_request_or_failure_rate", "error_node_unknown", "chain_is_not_verified_physical_path"}
	if q.op == "storage" {
		disk, err := historyStorage(tx, q.database, history)
		out["data"] = disk
		return err
	}
	if q.op == "health" {
		return queryHealth(tx, modern, now, out)
	}
	if q.op == "evidence" {
		rows, err := eventPage(tx, q, modern)
		if err != nil {
			return err
		}
		out["query"] = object{"id": q.id}
		out["data"] = rows
		out["found"] = len(rows) > 0
		if len(rows) == 0 {
			out["limitations"] = append(out["limitations"].([]string), "unknown_or_expired_id")
		}
		return nil
	}
	if q.window == "overlap" {
		out["limitations"] = append(out["limitations"].([]string), "interval_overlap_not_continuous_activity")
	}
	out["query"] = object{"start": q.start, "end_exclusive": q.end, "filters": q.filters, "stream": q.stream, "group_by": q.group, "window": q.window}
	coverage, err := coverageSummary(tx, q.start, q.end, modern, q.op == "coverage")
	if err != nil {
		return err
	}
	if history {
		var gap bool
		err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM history_changes
    WHERE state='recovered' AND previous_ts<? AND ts>=?)`, q.end, q.start).Scan(&gap)
		if err != nil {
			return err
		}
		coverage["storage_gap"] = gap
		if gap {
			coverage["status"] = "partial"
		}
	}
	coverage["detail_window_exceeded"] = q.start < now-7*86400
	if coverage["status"] != "observed" {
		out["limitations"] = append(out["limitations"].([]string), "incomplete_or_unknown_coverage")
	}
	if history && q.start < now-7*86400 {
		out["limitations"] = append(out["limitations"].([]string), "detail_retention_boundary")
	}
	out["coverage"] = coverage
	var rows []object
	if q.op == "rollups" || q.op == "runtime" || q.op == "timeline" {
		if q.op == "rollups" {
			out["bucket"] = q.bucket
			out["bucket_timezone"] = "UTC"
		}
		if q.op != "timeline" {
			out["limitations"] = append(out["limitations"].([]string), "whole_intersecting_buckets")
		}
		if history {
			rows, err = historyPage(tx, q)
		} else {
			rows = []object{}
			out["limitations"] = append(out["limitations"].([]string), "history_not_recorded")
		}
	} else if q.op == "coverage" {
		rows = []object{}
		if modern {
			rows, err = selectObjects(tx, `SELECT seq,ts,run,version,stream,state,records,logs_open FROM collection_marks
    WHERE ts>=? AND ts<? AND (?='' OR stream=?) ORDER BY ts,seq LIMIT ? OFFSET ?`, q.start, q.end, q.stream, q.stream, q.limit+1, q.offset)
		}
	} else {
		rows, err = eventPage(tx, q, modern)
	}
	if err != nil {
		return err
	}
	page := object{"limit": q.limit, "offset": q.offset, "next_offset": nil, "truncated": len(rows) > q.limit}
	if len(rows) > q.limit {
		rows = rows[:q.limit]
		page["next_offset"] = q.offset + q.limit
	}
	if len(rows) == 0 {
		out["limitations"] = append(out["limitations"].([]string), "empty_page_not_proof_of_zero")
	}
	out["pagination"] = page
	out["data"] = rows
	return nil
}

func eventPage(tx *sql.Tx, q queryOptions, modern bool) ([]object, error) {
	// v0.2.0 databases are queried in place without running migrations.
	context := `LEFT JOIN event_context c USING(id)`
	if !modern {
		context = `LEFT JOIN (SELECT NULL id,NULL captured,NULL run,NULL source_port,NULL destination_ip,NULL reported_route,NULL chain,NULL upload,NULL has_download,NULL reason,NULL sniff_host,NULL inbound,NULL log_level) c USING(id)`
	}
	stmt := `WITH evidence AS (SELECT e.id,e.kind,e.ts first_seen,
 CASE WHEN e.kind='error' THEN e.ts ELSE t.seen END last_seen,
 NULLIF(t.started,0) started_at,NULLIF(e.source,'') device,c.source_port,
 NULLIF(e.domain,'') domain,c.sniff_host,c.destination_ip,CAST(NULLIF(t.port,0) AS INTEGER) port,NULLIF(t.network,'') network,c.inbound,
 NULLIF(e.route,'') route,c.reported_route,NULLIF(NULLIF(e.rule,''),'/') rule,
 CASE WHEN e.kind='connection' THEN NULLIF(t.node,'') END node,c.chain,
 c.upload upload_bytes,CASE WHEN e.kind='connection' AND (c.has_download OR t.download>0) THEN t.download END download_bytes,
 NULLIF(e.error,'') error,c.log_level,c.reason reason_fragments,c.captured context_at,c.run,
 CASE WHEN c.id IS NULL THEN 'legacy' ELSE 'observed' END provenance,
 CASE WHEN e.kind='error' THEN 'logs' ELSE 'connections' END stream
 FROM events e LEFT JOIN event_transport t USING(id) ` + context + `) SELECT `
	order := "first_seen,id"
	if len(q.group) > 0 {
		keys := strings.Join(q.group, ",")
		stmt += keys + ",count(*) AS records,min(first_seen) AS earliest,max(first_seen) AS latest"
		order = "records DESC," + keys
	} else {
		stmt += "*"
	}
	stmt += " FROM evidence"
	if q.op == "evidence" {
		return selectObjects(tx, stmt+" WHERE id=?", q.id)
	}
	if q.window == "overlap" {
		stmt += " WHERE COALESCE(last_seen,first_seen)>=? AND first_seen<?"
	} else {
		stmt += " WHERE first_seen>=? AND first_seen<?"
	}
	args := []any{q.start, q.end}
	for _, key := range dimensions {
		v, ok := q.filters[key]
		if !ok {
			continue
		}
		if key == "hop" {
			stmt += " AND EXISTS (SELECT 1 FROM json_each(chain) WHERE value=?)"
		} else {
			stmt += " AND " + key + "=?"
		}
		args = append(args, v)
	}
	if len(q.group) > 0 {
		stmt += " GROUP BY " + strings.Join(q.group, ",")
	}
	return selectObjects(tx, stmt+" ORDER BY "+order+" LIMIT ? OFFSET ?", append(args, q.limit+1, q.offset)...)
}
