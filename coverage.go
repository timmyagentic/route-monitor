package main

import "database/sql"

// Each good connection snapshot accounts for one nominal sampling slot.
// Gaps are intervals between observations, not inferred network outages.
// A quiet warning stream has no heartbeat of its own.
func coverageSummary(tx *sql.Tx, start, end int64, modern, detail bool) (object, error) {
	result := object{"status": "unknown", "expected_interval_seconds": 5}
	if !modern {
		return result, nil
	}
	rows, err := tx.Query(`SELECT ts,stream,state,records,logs_open FROM collection_marks
 WHERE ts>=? AND ts<? ORDER BY ts,seq`, start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var first, last *int64
	var omitted, paused int64
	var frames, empty, logs, open, unparsed, interruptions, failed, gaps int64
	var gapList []object
	gap := func(from, to int64) {
		if to-from <= 10 {
			return
		}
		gaps++
		if detail && len(gapList) < 100 {
			gapList = append(gapList, object{"from": from, "to": to})
		}
	}
	for rows.Next() {
		var ts, n int64
		var stream, state string
		var logsOpen sql.NullBool
		if err := rows.Scan(&ts, &stream, &state, &n, &logsOpen); err != nil {
			return nil, err
		}
		switch state {
		case "frame":
			if stream == "logs" {
				logs++
				continue
			}
			if last == nil {
				first = &ts
				gap(start, ts)
			} else {
				gap(*last, ts)
			}
			last = &ts
			frames++
			if logsOpen.Bool {
				open++
			}
			if n == 0 {
				empty++
			}
		case "unparsed":
			unparsed++
		case "connect_failed", "disconnected", "stopped":
			interruptions++
		case "detail_omitted":
			omitted += n
		case "critical_disk", "space_unknown":
			paused += n
		case "write_failed":
			failed += n
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if last != nil {
		gap(*last, end)
	}
	status := "partial"
	if frames == 0 && logs == 0 && interruptions+unparsed+failed+omitted+paused == 0 {
		status = "unknown"
	} else if frames > 0 && frames == open && gaps+unparsed+interruptions+failed+omitted+paused == 0 {
		status = "observed"
	}
	result["omitted_observations"] = omitted
	result["paused_writes"] = paused
	result["status"] = status
	result["first_snapshot"] = first
	result["last_snapshot"] = last
	result["snapshots"] = frames
	result["empty_snapshots"] = empty
	result["snapshots_with_log_subscription"] = open
	result["parsed_warnings"] = logs
	result["unparsed_frames"] = unparsed
	result["interruptions"] = interruptions
	result["failed_writes"] = failed
	result["snapshot_gaps_over_10s"] = gaps
	if detail {
		result["gap_intervals"] = gapList
		result["gaps_truncated"] = gaps > int64(len(gapList))
	}
	return result, nil
}

func queryHealth(tx *sql.Tx, modern bool, now int64, out object) error {
	data := object{"database_readable": true, "last_snapshot": nil, "snapshot_age_seconds": nil, "latest_marks": []object{}}
	out["data"] = data
	if !modern {
		return nil
	}
	marks, err := selectObjects(tx, `SELECT ts,run,version,stream,state,records,logs_open FROM collection_marks
 WHERE seq IN (SELECT max(seq) FROM collection_marks GROUP BY stream) ORDER BY seq`)
	if err != nil {
		return err
	}
	data["latest_marks"] = marks
	var last *int64
	if err = tx.QueryRow("SELECT max(ts) FROM collection_marks WHERE stream='connections' AND state='frame'").Scan(&last); err != nil {
		return err
	}
	if last != nil {
		data["last_snapshot"] = *last
		data["snapshot_age_seconds"] = now - *last
	}
	return nil
}
