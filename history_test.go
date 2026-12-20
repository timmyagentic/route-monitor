package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// Isolate every SQLite fixture from the developer's and the CI runner's
// free space. Pressure tests override only their own Store.
func TestMain(m *testing.M) {
	volumeFree = func(string) (int64, error) { return 8 << 30, nil }
	os.Exit(m.Run())
}

func TestHistoryUnknownVolume(t *testing.T) {
	s, p := fixtureStore(t)
	s.free = func() (int64, error) { return 0, errors.New("volume unavailable") }
	now := time.Now().Unix()
	if err := s.record(collectionMark{At: now - 1, Stream: "connections", State: "frame"}, nil); !errors.Is(err, errPaused) {
		t.Fatal(err)
	}
	s.free = func() (int64, error) { return detailReserve, nil }
	if err := s.record(collectionMark{At: now, Stream: "connections", State: "frame"}, nil); err != nil {
		t.Fatal(err)
	}
	r := queryResult(t, p, "timeline", "--stream", "storage")
	if r["data"].([]any)[0].(object)["state"] != "space_unknown" {
		t.Fatal(r)
	}
}

func TestHistoryRollupsSurvivePruning(t *testing.T) {
	s, p := fixtureStore(t)
	day := time.Now().UTC().Truncate(24*time.Hour).Unix() - 10*86400
	for i, ts := range []int64{day + 1, day + 2, day + 3601} {
		events := []Event{{ID: "a", Time: ts, Kind: "connection", Route: "JP"}}
		if i == 2 {
			events = append(events, Event{ID: "b", Time: ts, Kind: "error", Route: "JP", Error: "连接超时"})
		}
		s.lastPrune = time.Now().Unix()
		if err := s.record(collectionMark{At: ts, Stream: "connections", State: "frame", Records: len(events)}, events); err != nil {
			t.Fatal(err)
		}
	}
	s.lastPrune = 0
	if err := s.record(collectionMark{At: time.Now().Unix(), Stream: "connections", State: "frame"}, nil); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow("SELECT count(*) FROM events").Scan(&n); err != nil || n != 0 {
		t.Fatal(err, n)
	}
	hourly := queryResult(t, p, "rollups", "--bucket", "hour", "--kind", "sampling", "--start", fmt.Sprint(day), "--end", fmt.Sprint(day+86400))["data"].([]any)
	if len(hourly) != 2 || hourly[0].(object)["snapshots"] != float64(2) {
		t.Fatal(hourly)
	}
	r := queryResult(t, p, "rollups", "--bucket", "day", "--start", fmt.Sprint(day), "--end", fmt.Sprint(day+86400), "--kind", "connection")
	rows := r["data"].([]any)
	if len(rows) != 1 || rows[0].(object)["first_seen"] != float64(1) || rows[0].(object)["observations"] != float64(3) {
		t.Fatal(r)
	}
}

func TestHistoryPressureAndRecovery(t *testing.T) {
	s, p := fixtureStore(t)
	available := int64(detailReserve)
	s.free = func() (int64, error) { return available, nil }
	now := time.Now().Unix() - 50
	frame := func(ts int64, id string) error {
		return s.record(collectionMark{Stream: "logs", At: ts, State: "frame", Records: 1, Bytes: 128, ParseUS: 7}, []Event{{Time: ts, ID: id, Kind: "error", Domain: "test.example", Error: "连接超时", Route: "JP"}})
	}
	if err := frame(now, "a"); err != nil {
		t.Fatal(err)
	}
	available--
	if err := frame(now+1, "b"); err != nil {
		t.Fatal(err)
	}
	available = pauseReserve - 1
	if err := frame(now+2, "c"); !errors.Is(err, errPaused) {
		t.Fatal(err)
	}
	if err := frame(now+22, "d"); !errors.Is(err, errPaused) {
		t.Fatal(err)
	}
	available = detailReserve
	if err := frame(now+40, "e"); err != nil {
		t.Fatal(err)
	}
	if r := queryResult(t, p, "errors"); len(r["data"].([]any)) != 2 {
		t.Fatal(r)
	}
	cov := queryResult(t, p, "coverage")["coverage"].(object)
	if cov["omitted_observations"] != float64(1) || cov["paused_writes"] != float64(2) || cov["status"] != "partial" {
		t.Fatal(cov)
	}
	r := queryResult(t, p, "timeline", "--stream", "storage")
	states := []string{}
	for _, row := range r["data"].([]any) {
		states = append(states, row.(object)["state"].(string))
	}
	if strings.Join(states, ",") != "full,low_disk,critical_disk,recovered,full" {
		t.Fatal(states)
	}
	gap := queryResult(t, p, "coverage", "--start", fmt.Sprint(now+10), "--end", fmt.Sprint(now+20))["coverage"].(object)
	if gap["storage_gap"] != true {
		t.Fatal("missed a window within a pause", gap)
	}
	var seen, omitted, details, frames int
	if err := s.db.QueryRow("SELECT sum(observations),sum(omitted),sum(first_seen) FROM history_hours").Scan(&seen, &omitted, &details); err != nil || seen != 3 || omitted != 1 || details != 2 {
		t.Fatal(seen, omitted, details, err)
	}
	if err := s.db.QueryRow("SELECT sum(log_frames) FROM history_minutes").Scan(&frames); err != nil || frames != 3 {
		t.Fatal(frames, err)
	}
}

func TestHistoryBudgetRollsBackDetailOnly(t *testing.T) {
	s, p := fixtureStore(t)
	s.free = func() (int64, error) { return 10 << 30, nil }
	now := time.Now().Unix()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	used, err := usedBytes(tx)
	tx.Rollback()
	if err != nil {
		t.Fatal(err)
	}
	s.budget = used + 8192
	huge := Event{Time: now, Kind: "error", Domain: "test.example", Rule: strings.Repeat("b", 40000), ID: "oversize"}
	if err = s.record(collectionMark{Stream: "logs", At: now, State: "frame", Records: 1}, []Event{huge}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err = s.db.QueryRow("SELECT (SELECT count(*) FROM events)+(SELECT count(*) FROM domain_handling)+(SELECT count(*) FROM event_context)").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	rows := queryResult(t, p, "rollups")["data"].([]any)
	if len(rows) != 1 || rows[0].(object)["omitted_observations"] != float64(1) {
		t.Fatal(rows)
	}
	if r := queryResult(t, p, "runtime")["data"].([]any)[0].(object); r["mode"] != "budget" || r["heap_bytes"] == nil || r["cpu_ms"] == nil {
		t.Fatal(r)
	}
}

func TestHistoryUpgradeAndOldReader(t *testing.T) {
	s, p := fixtureStore(t)
	_, err := s.db.Exec(`DROP TABLE history_hours;DROP TABLE sampling_hours;DROP TABLE history_minutes;DROP TABLE history_changes;DELETE FROM app_migrations WHERE name='passive_history_v1';
 INSERT INTO events VALUES('existing','old.example','test','DIRECT','Match/','error','连接超时',unixepoch()-2);
 INSERT INTO collection_marks(ts,run,version,stream,state,records) VALUES(unixepoch()-2,'before','old','service','started',0)`)
	if err != nil {
		t.Fatal(err)
	}
	s.db.Close()
	before := queryResult(t, p, "rollups")
	if len(before["data"].([]any)) != 0 || before["provenance"].(object)["history_schema"] != false {
		t.Fatal(before)
	}
	for range 2 {
		s, err = openStore(p)
		if err != nil {
			t.Fatal(err)
		}
		s.db.Close()
		row := queryResult(t, p, "rollups")["data"].([]any)[0].(object)
		if row["first_seen"] != float64(1) || row["backfilled"] != float64(1) || row["observations"] != nil {
			t.Fatal(row)
		}
		if n := len(queryResult(t, p, "timeline")["data"].([]any)); n != 1 {
			t.Fatal(n)
		}
	}
}

func TestHistoryHasNoBackgroundWriterAndPreservesGaps(t *testing.T) {
	s, p := fixtureStore(t)
	at := time.Now().Unix() - 50
	s.free = func() (int64, error) { return 8 << 30, nil }
	for _, m := range []collectionMark{
		{At: at, State: "started", Stream: "service"},
		{At: at, State: "frame", Stream: "connections"},
		{At: at + 1, State: "disconnected", Stream: "connections"},
		{At: at + 1, State: "retry_wait", Stream: "connections", WaitMS: 1020},
		{At: at + 34, State: "connected", Stream: "connections"},
		{At: at + 35, State: "frame", Stream: "connections"},
	} {
		if err := s.record(m, nil); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"timeline", "--start", fmt.Sprint(at + 3), "--end", fmt.Sprint(at + 20)}
	rows := queryResult(t, p, args...)["data"].([]any)
	if len(rows) != 1 || rows[0].(object)["state"] != "snapshot_gap" || rows[0].(object)["previous_ts"] != float64(at) {
		t.Fatal(rows)
	}
	retry := queryResult(t, p, "timeline", "--stream", "connections", "--limit", "1", "--offset", "1")
	if retry["data"].([]any)[0].(object)["wait_ms"] != float64(1020) {
		t.Fatal(retry)
	}
	queryResult(t, p, "storage")
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"timeline", "rollups", "runtime", "storage"} {
		queryResult(t, p, op)
	}
}
