package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func queryResult(t *testing.T, db string, args ...string) object {
	t.Helper()
	if db != "" {
		args = append(args, "--database", db)
	}
	var buf bytes.Buffer
	status := runQuery(args, &buf)
	var r object
	err := json.Unmarshal(buf.Bytes(), &r)
	if err != nil || status != 0 || r["ok"] != true || r["schema_version"] != float64(1) {
		t.Fatal(status, err, buf.String())
	}
	return r
}

func fixtureStore(t *testing.T) (*Store, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "history #?.db")
	s, err := openStore(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.db.Close() })
	return s, p
}

func TestAgentQueryPagesAndEvidence(t *testing.T) {
	s, p := fixtureStore(t)
	now := time.Now().Unix() - 20
	raw := `{"connections":[{"id":"b","start":"2026-01-02T00:00:00Z","metadata":{"sourceIP":"192.0.2.4","destinationPort":"443","host":"example.org","network":"tcp"},"chains":["Tokyo","relay","JP"],"download":0},{"id":"a","metadata":{"sourceIP":"192.0.2.4","destinationPort":"443","host":"example.org","network":"tcp"},"chains":["Tokyo","relay","JP"]}]}`
	events, err := snapshot([]byte(raw), now)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.put(events); err != nil {
		t.Fatal(err)
	}
	errEvent, ok := parseLog([]byte(`{"type":"warning","payload":"[TCP] dial JP (match Match/) 192.0.2.4:6543 --> example.org:443 error: connect: connection refused, cookie: TOPSECRET"}`), "err", now+1)
	if !ok {
		t.Fatal("parse")
	}
	if err = s.put([]Event{errEvent}); err != nil {
		t.Fatal(err)
	}
	args := []string{"connections", "--device", "192.0.2.4", "--node", "Tokyo", "--hop", "relay", "--domain", "example.org", "--route", "JP", "--port", "443", "--limit", "1"}
	first := queryResult(t, p, args...)
	if first["pagination"].(object)["next_offset"] != float64(1) || first["data"].([]any)[0].(object)["id"] != "conn:a" {
		t.Fatal(first)
	}
	if first["data"].([]any)[0].(object)["download_bytes"] != nil {
		t.Fatal("missing byte counter treated as zero")
	}
	second := queryResult(t, p, append(args, "--offset", "1")...)
	item := second["data"].([]any)[0].(object)
	if second["pagination"].(object)["truncated"] != false || item["id"] != "conn:b" || item["download_bytes"] != float64(0) || len(item["chain"].([]any)) != 3 {
		t.Fatal(second)
	}
	r := queryResult(t, p, "evidence", "--id", "err")
	ev := r["data"].([]any)[0].(object)
	if ev["node"] != nil || ev["chain"] != nil || ev["download_bytes"] != nil || ev["reason_fragments"] != "connection refused" || ev["reported_route"] != "JP" || strings.Contains(fmt.Sprint(r), "TOPSECRET") {
		t.Fatal(r)
	}
	if queryResult(t, p, "evidence", "--id", "not-present")["found"] != false {
		t.Fatal("invented evidence")
	}
	g := queryResult(t, p, "events", "--start", fmt.Sprint(now), "--end", fmt.Sprint(now+1), "--group-by", "device,route,domain")
	if rows := g["data"].([]any); len(rows) != 1 || rows[0].(object)["records"] != float64(2) {
		t.Fatal(g)
	}
	if rows := queryResult(t, p, "errors", "--node", "Tokyo")["data"].([]any); len(rows) != 0 {
		t.Fatal("attributed error to node")
	}
}

func TestAgentReadOnlyLegacyAndUpgrade(t *testing.T) {
	p := filepath.Join(t.TempDir(), "history.db")
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE events (id TEXT PRIMARY KEY, domain TEXT NOT NULL, source TEXT, route TEXT, rule TEXT, kind TEXT, error TEXT, ts INTEGER);
 CREATE TABLE event_transport(id TEXT PRIMARY KEY,network TEXT NOT NULL,port INTEGER NOT NULL,node TEXT NOT NULL,download INTEGER NOT NULL,seen INTEGER NOT NULL,started INTEGER NOT NULL DEFAULT 0);
 INSERT INTO events VALUES('old','example.org','192.0.2.1','HK','Match/','connection','',unixepoch()-30);
 INSERT INTO event_transport VALUES('old','tcp',443,'historical',50,unixepoch()-10,0);
 CREATE TABLE correction_settings(id INTEGER PRIMARY KEY,paused INTEGER NOT NULL);
 INSERT INTO correction_settings VALUES(1,1);`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	before, _ := os.ReadFile(p)
	inspect := func() {
		t.Helper()
		r := queryResult(t, p, "events")
		e := r["data"].([]any)[0].(object)
		if e["started_at"] != nil || e["chain"] != nil || e["node"] != "historical" || e["provenance"] != "legacy" || r["coverage"].(object)["status"] != "unknown" {
			t.Fatal(r)
		}
	}
	inspect()
	queryResult(t, p, "health")
	queryResult(t, p, "coverage")
	after, _ := os.ReadFile(p)
	entries, _ := os.ReadDir(filepath.Dir(p))
	if !bytes.Equal(before, after) || len(entries) != 1 {
		t.Fatal("query modified legacy store")
	}
	for i := 0; i < 2; i++ {
		s, err := openStore(p)
		if err != nil {
			t.Fatal(err)
		}
		var paused int
		if err = s.db.QueryRow("SELECT paused FROM correction_settings").Scan(&paused); err != nil || paused != 1 {
			t.Fatal("changed setting", err)
		}
		inspect()
		s.db.Close()
	}
}

func TestQueryBoundaries(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	queryResult(t, "", "capabilities")
	for _, args := range [][]string{{}, {"probe"}, {"events"}, {"health", "--check-controller"}, {"events", "--limit", "0"}, {"events", "--offset", "-1"}, {"events", "--group-by", "id; DROP TABLE events"}, {"errors", "--since", "-1d"}, {"errors", "--start", "5", "--end", "5"}, {"evidence"}, {"coverage", "--node", "no"}, {"capabilities", "--service"}} {
		var b bytes.Buffer
		var r object
		if runQuery(args, &b) == 0 || json.Unmarshal(b.Bytes(), &r) != nil || r["ok"] != false {
			t.Fatalf("%v: %v", args, b.String())
		}
	}
	entries, _ := os.ReadDir(root)
	if len(entries) != 0 {
		t.Fatal("created database or config")
	}
}

func TestCoverageInterruptedAndRecovered(t *testing.T) {
	s, p := fixtureStore(t)
	now := time.Now().Unix()
	yes := true
	frame := func(at int64) error {
		return s.record(collectionMark{At: at, Stream: "connections", State: "frame", LogsOpen: &yes}, nil)
	}
	if err := frame(now - 40); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("CREATE TRIGGER refuse BEFORE INSERT ON collection_marks BEGIN SELECT RAISE(ABORT, 'failure'); END"); err != nil {
		t.Fatal(err)
	}
	if err := frame(now - 35); err == nil {
		t.Fatal("expected failed write")
	}
	if _, err := s.db.Exec("DROP TRIGGER refuse"); err != nil {
		t.Fatal(err)
	}
	if err := frame(now - 10); err != nil {
		t.Fatal(err)
	}
	for _, m := range []collectionMark{{At: now - 8, Stream: "logs", State: "disconnected"}, {At: now - 7, Stream: "logs", State: "connected"}, {At: now - 5, Stream: "logs", State: "unparsed"}} {
		if err := s.record(m, nil); err != nil {
			t.Fatal(err)
		}
	}
	r := queryResult(t, p, "coverage", "--since", "42s", "--end", fmt.Sprint(now), "--stream", "logs")
	c := r["coverage"].(object)
	if c["status"] != "partial" || c["empty_snapshots"] != float64(2) || c["snapshot_gaps_over_10s"] != float64(1) || c["failed_writes"] != float64(1) || c["unparsed_frames"] != float64(1) || len(r["data"].([]any)) != 3 {
		t.Fatal(r)
	}
}

func TestOnlyExistingPassiveStreams(t *testing.T) {
	a := newTestApp(t)
	var mu sync.Mutex
	paths := map[string]int{}
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths[r.URL.RequestURI()]++
		mu.Unlock()
		c, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		switch r.URL.Path {
		case "/connections":
			c.WriteMessage(websocket.TextMessage, []byte(`{"connections":[]}`))
			c.WriteMessage(websocket.TextMessage, []byte(`{"connections":[{"id":"abc","metadata":{"host":"test.example","network":"tcp","destinationPort":"443"},"chains":["one","JP"]}]}`))
		case "/logs":
			c.WriteJSON(map[string]string{"type": "warning", "payload": "not a dial error"})
			for i := 0; i < 3; i++ {
				c.WriteJSON(map[string]string{"type": "warning", "payload": "[TCP] dial JP (match Match/) 192.0.2.1:3000 --> test.example:443 error: timeout"})
			}
		}
		c.ReadMessage()
	}))
	defer srv.Close()
	a.router = newRouter(srv.URL, "test")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	wg.Go(func() { a.collect(ctx, "connections", "/connections?interval=5000") })
	wg.Go(func() { a.collect(ctx, "logs", "/logs?level=warning") })
	for ctx.Err() == nil {
		var n int
		if err := a.store.db.QueryRow("SELECT count(*) FROM events").Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 4 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	wg.Wait()
	var frames, unknown, disconnected, probes, events int
	err := a.store.db.QueryRow(`SELECT sum(state='frame'),sum(state='unparsed'),sum(state='disconnected'),(SELECT count(*) FROM probe_log),(SELECT count(*) FROM events) FROM collection_marks`).Scan(&frames, &unknown, &disconnected, &probes, &events)
	if err != nil || frames != 5 || unknown != 1 || disconnected != 2 || probes != 0 || events != 4 {
		t.Fatal(frames, unknown, disconnected, probes, events, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 2 || paths["/connections?interval=5000"] != 1 || paths["/logs?level=warning"] != 1 {
		t.Fatal(paths)
	}
}

func TestQueryClosedWALDoesNotCreateSidecars(t *testing.T) {
	s, p := fixtureStore(t)
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(p)
	queryResult(t, p, "events")
	after, _ := os.ReadFile(p)
	names, err := os.ReadDir(filepath.Dir(p))
	if err != nil || len(names) != 1 || !bytes.Equal(before, after) {
		t.Fatal("query touched the database directory", names, err)
	}
}

func TestQueryRejectsOrphanWAL(t *testing.T) {
	s, p := fixtureStore(t)
	s.db.Close()
	if err := os.WriteFile(p+"-wal", []byte("incomplete"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if runQuery([]string{"events", "--database", p}, &out) == 0 {
		t.Fatal("ignored journal")
	}
	if _, err := os.Stat(p + "-shm"); !os.IsNotExist(err) {
		t.Fatal("created sidecar")
	}
}

func TestPrivateSnapshotAndCounterTypes(t *testing.T) {
	input := `{"connections":[{"id":"a","metadata":{"sourcePort":456,"destinationPort":"443","host":"safe.example","network":"tcp","sourceIP":"192.0.2.8","inboundName":"Bearer PRIVATE"},"chains":["node","https://example.org/PRIVATE","JP"],"rule":"rule","rulePayload":"https://example.org/PRIVATE"},{"id":""}]}`
	ev, err := snapshot([]byte(input), time.Now().Unix())
	if len(ev) != 1 || err == nil || ev[0].SourcePort != 456 || strings.Contains(fmt.Sprint(ev), "PRIVATE") {
		t.Fatal("lost valid metadata or retained sensitive text", err)
	}
}

func TestObservationWindow(t *testing.T) {
	s, p := fixtureStore(t)
	now := time.Now().Unix()
	for _, at := range []int64{now - 600, now - 1} {
		if err := s.put([]Event{{ID: "one", Kind: "connection", Time: at, Node: "n"}}); err != nil {
			t.Fatal(err)
		}
	}
	if r := queryResult(t, p, "connections", "--since", "1m"); len(r["data"].([]any)) != 0 {
		t.Fatal("misstated first observation")
	}
	r := queryResult(t, p, "connections", "--since", "1m", "--window", "overlap")
	if len(r["data"].([]any)) != 1 {
		t.Fatal(r)
	}
}
