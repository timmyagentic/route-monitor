package main

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

// These are admission limits for new details. Counters and SQLite overhead
// can still grow. Do not remove existing evidence to make room for a sample.
const (
	detailBudget  = 512 << 20
	detailReserve = 4 << 30
	pauseReserve  = 1 << 30
)

var errPaused = errors.New("history writes paused for disk protection")

type historyState struct {
	path       string
	free       func() (int64, error)
	budget     int64
	mode       string
	lastFrame  int64
	lastMinute int64
}

var volumeFree = filesystemFree

func filesystemFree(path string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(filepath.Dir(path), &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

func usedBytes(tx *sql.Tx) (int64, error) {
	var used int64
	err := tx.QueryRow(`SELECT (page_count-freelist_count)*page_size FROM pragma_page_count,pragma_freelist_count,pragma_page_size`).Scan(&used)
	return used, err
}

// The migration and the initial counters are one transaction. Old events
// cannot tell us how many times they appeared in connection snapshots.
func (s *Store) initHistory(path string) error {
	s.historyState = historyState{path: path, free: func() (int64, error) { return volumeFree(path) }, budget: detailBudget}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`CREATE TABLE IF NOT EXISTS history_hours(
  hour INTEGER,kind TEXT,route TEXT,error TEXT,first_seen INTEGER,observations INTEGER,
  omitted INTEGER,legacy_seen INTEGER,PRIMARY KEY(hour,kind,route,error));
 CREATE TABLE IF NOT EXISTS sampling_hours(
  hour INTEGER PRIMARY KEY, snapshots INTEGER,empty_snapshots INTEGER,logs_open INTEGER,
  warnings INTEGER,unparsed INTEGER,disconnected INTEGER,failed_writes INTEGER,omitted INTEGER);
 CREATE TABLE IF NOT EXISTS history_minutes(
  minute INTEGER,run TEXT,ts INTEGER,version TEXT,mode TEXT,free_bytes INTEGER,used_bytes INTEGER,
  wal_bytes INTEGER,heap_bytes INTEGER,cpu_ms INTEGER,frames INTEGER,empty_frames INTEGER,
  log_frames INTEGER,unparsed INTEGER,omitted INTEGER,frame_bytes INTEGER,max_parse_us INTEGER,
  max_store_us INTEGER,PRIMARY KEY(minute,run));
 CREATE TABLE IF NOT EXISTS history_changes(
  seq INTEGER PRIMARY KEY,ts INTEGER,run TEXT,version TEXT,stream TEXT,state TEXT,
  records INTEGER,wait_ms INTEGER,previous_ts INTEGER);
 CREATE INDEX IF NOT EXISTS changes_by_time ON history_changes(ts);
 CREATE INDEX IF NOT EXISTS change_intervals ON history_changes(previous_ts,ts) WHERE previous_ts IS NOT NULL;`)
	if err != nil {
		return err
	}
	result, err := tx.Exec("INSERT OR IGNORE INTO app_migrations(name) VALUES('passive_history_v1')")
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 0 {
		_, err = tx.Exec(`INSERT INTO history_hours
    SELECT ts/3600*3600,kind,coalesce(route,''),coalesce(error,''),count(*),0,0,count(*)
    FROM events GROUP BY 1,2,3,4;
    INSERT INTO sampling_hours
    SELECT ts/3600*3600,sum(stream='connections' AND state='frame'),
    sum(stream='connections' AND state='frame' AND records=0),
    sum(stream='connections' AND state='frame' AND coalesce(logs_open,0)),
    sum(stream='logs' AND state='frame'),sum(state='unparsed'),sum(state='disconnected'),
    sum(CASE WHEN state='write_failed' THEN records ELSE 0 END),0
    FROM collection_marks GROUP BY 1;
    INSERT INTO history_changes(ts,run,version,stream,state,records)
    SELECT ts,run,version,stream,state,records FROM collection_marks
    WHERE state NOT IN ('frame','unparsed') ORDER BY seq;`)
		if err != nil {
			return err
		}
	}
	if err = tx.QueryRow("SELECT coalesce(max(ts),0) FROM collection_marks WHERE stream='connections' AND state='frame'").Scan(&s.lastFrame); err != nil {
		return err
	}
	if err = tx.QueryRow("SELECT coalesce((SELECT mode FROM history_minutes ORDER BY minute DESC,ts DESC LIMIT 1),'')").Scan(&s.mode); err != nil {
		return err
	}
	return tx.Commit()
}

type hourKey struct {
	hour               int64
	kind, route, cause string
}

func recordHours(tx *sql.Tx, events []Event, inserted []bool, details bool) error {
	type counts struct{ first, seen, omitted int }
	buckets := make(map[hourKey]counts)
	for i, v := range events {
		key := hourKey{v.Time / 3600 * 3600, v.Kind, v.Route, v.Error}
		c := buckets[key]
		c.seen++
		if !details {
			c.omitted++
		} else if inserted[i] {
			c.first++
		}
		buckets[key] = c
	}
	for k, c := range buckets {
		if _, err := tx.Exec(`INSERT INTO history_hours VALUES(?,?,?,?,?,?,?,0)
   ON CONFLICT(hour,kind,route,error) DO UPDATE SET
   first_seen=first_seen+excluded.first_seen,observations=observations+excluded.observations,
   omitted=omitted+excluded.omitted`, k.hour, k.kind, k.route, k.cause, c.first, c.seen, c.omitted); err != nil {
			return err
		}
	}
	return nil
}

func recordSamplingHour(tx *sql.Tx, m collectionMark) error {
	snapshot := m.Stream == "connections" && m.State == "frame"
	open := m.LogsOpen != nil && *m.LogsOpen
	var failed, omitted int
	switch m.State {
	case "write_failed", "space_unknown", "critical_disk":
		failed = m.Records
	case "detail_omitted":
		omitted = m.Records
	case "frame", "disconnected", "unparsed":
	default:
		return nil
	}
	_, err := tx.Exec(`INSERT INTO sampling_hours VALUES(?,?,?,?,?,?,?,?,?)
 ON CONFLICT(hour) DO UPDATE SET snapshots=snapshots+excluded.snapshots,
 empty_snapshots=empty_snapshots+excluded.empty_snapshots,logs_open=logs_open+excluded.logs_open,
 warnings=warnings+excluded.warnings,unparsed=unparsed+excluded.unparsed,
 disconnected=disconnected+excluded.disconnected,failed_writes=failed_writes+excluded.failed_writes,
 omitted=omitted+excluded.omitted`, m.At/3600*3600, snapshot, snapshot && m.Records == 0, snapshot && open,
		m.Stream == "logs" && m.State == "frame", m.State == "unparsed", m.State == "disconnected", failed, omitted)
	return err
}

func processCPU() any {
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) != nil {
		return nil
	}
	return (ru.Utime.Nano() + ru.Stime.Nano()) / 1e6
}

// Piggyback on existing writes. Sample process gauges only on the first
// callback of a minute, accumulate frame statistics in the same transaction.
func (s *Store) recordMinute(tx *sql.Tx, m collectionMark, mode string, available, used int64, omitted int, started time.Time) error {
	minute := m.At / 60 * 60
	if minute != s.lastMinute {
		var mem runtime.MemStats
		runtime.ReadMemStats(&mem)
		var wal int64
		if info, err := os.Stat(s.path + "-wal"); err == nil {
			wal = info.Size()
		}
		_, err := tx.Exec(`INSERT OR IGNORE INTO history_minutes VALUES(?,?,?,?,?,?,?,?,?,?,0,0,0,0,0,0,0,0)`,
			minute, s.run, m.At, version, mode, available, used, wal, mem.HeapAlloc, processCPU())
		if err != nil {
			return err
		}
	}
	frame := m.State == "frame"
	_, err := tx.Exec(`UPDATE history_minutes SET ts=max(ts,?),mode=?,free_bytes=min(free_bytes,?),
  used_bytes=max(used_bytes,?),frames=frames+?,empty_frames=empty_frames+?,log_frames=log_frames+?,
  unparsed=unparsed+?,omitted=omitted+?,frame_bytes=frame_bytes+?,
  max_parse_us=max(max_parse_us,?),max_store_us=max(max_store_us,?) WHERE minute=? AND run=?`,
		m.At, mode, available, used, frame && m.Stream == "connections", frame && m.Stream == "connections" && m.Records == 0,
		frame && m.Stream == "logs", m.State == "unparsed", omitted, m.Bytes, m.ParseUS, time.Since(started).Microseconds(), minute, s.run)
	return err
}

// A query reports complete UTC buckets intersecting the requested half-open
// interval. Never apportion a counter to the fraction inside the window.
func historyPage(tx *sql.Tx, q queryOptions) ([]object, error) {
	switch q.op {
	case "rollups":
		seconds := int64(3600)
		if q.bucket == "day" {
			seconds = 86400
		}
		if q.filters["kind"] == "sampling" {
			return selectObjects(tx, `SELECT hour/?*? AS bucket_start,sum(snapshots) snapshots,
 sum(empty_snapshots) empty_snapshots,sum(logs_open) snapshots_with_log_subscription,
 sum(warnings) parsed_warnings,sum(unparsed) unparsed_frames,sum(disconnected) disconnects,
 sum(failed_writes) missed_writes,sum(omitted) omitted_observations FROM sampling_hours
 WHERE hour>=? AND hour<? GROUP BY 1 ORDER BY 1 LIMIT ? OFFSET ?`, seconds, seconds, q.start/seconds*seconds, (q.end-1)/seconds*seconds+seconds, q.limit+1, q.offset)
		}
		stmt := `SELECT hour/?*? AS bucket_start,kind,route,error,sum(first_seen) AS first_seen,
    CASE WHEN sum(legacy_seen)>0 AND sum(observations)=0 THEN NULL ELSE sum(observations) END AS observations,sum(omitted) AS omitted_observations,sum(legacy_seen) AS backfilled
    FROM history_hours WHERE hour>=? AND hour<?`
		args := []any{seconds, seconds, q.start / seconds * seconds, (q.end-1)/seconds*seconds + seconds}
		for _, key := range []string{"kind", "route", "error"} {
			if v, ok := q.filters[key]; ok {
				stmt += " AND " + key + "=?"
				args = append(args, v)
			}
		}
		return selectObjects(tx, stmt+" GROUP BY 1,2,3,4 ORDER BY 1,2,3,4 LIMIT ? OFFSET ?", append(args, q.limit+1, q.offset)...)
	case "runtime":
		return selectObjects(tx, `SELECT * FROM history_minutes WHERE minute>=? AND minute<? ORDER BY minute,run LIMIT ? OFFSET ?`,
			q.start/60*60, q.end, q.limit+1, q.offset)
	case "timeline":
		return selectObjects(tx, `SELECT * FROM history_changes WHERE ts>=? AND (ts<? OR (previous_ts<? AND state IN ('recovered','snapshot_gap'))) AND (?='' OR stream=?) ORDER BY ts,seq LIMIT ? OFFSET ?`,
			q.start, q.end, q.end, q.stream, q.stream, q.limit+1, q.offset)
	}
	return nil, errors.New("unsupported history query")
}

func historyStorage(tx *sql.Tx, path string, history bool) (object, error) {
	used, err := usedBytes(tx)
	if err != nil {
		return nil, err
	}
	disk := object{"used_bytes": used, "budget_bytes": detailBudget, "detail_reserve_bytes": detailReserve, "critical_reserve_bytes": pauseReserve}
	available, err := volumeFree(path)
	mode := "full"
	switch {
	case err != nil:
		mode = "space_unknown"
	case available < pauseReserve:
		mode = "critical_disk"
	case available < detailReserve:
		mode = "low_disk"
	case used >= detailBudget:
		mode = "budget"
	}
	disk["mode"] = mode
	disk["free_bytes"] = nil
	if err == nil {
		disk["free_bytes"] = available
	}
	if history {
		disk["recent"], err = selectObjects(tx, "SELECT ts,mode,free_bytes,used_bytes,wal_bytes,omitted FROM history_minutes ORDER BY minute DESC,ts DESC LIMIT 1")
		return disk, err
	}
	return disk, nil
}
