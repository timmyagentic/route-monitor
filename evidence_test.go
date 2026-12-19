package main

import (
	"strings"
	"testing"
	"time"
)

func TestPassiveEvidenceSurvivesRepeatedSnapshots(t *testing.T) {
	s := newTestApp(t).store
	now := time.Now().Unix()
	for i, raw := range []string{
		`{"connections":[{"id":"a","start":"2026-01-01T00:00:00Z","metadata":{"host":"test.example","sourceIP":"192.0.2.5","sourcePort":"51000","destinationIP":"203.0.113.1","network":"tcp","destinationPort":"443"},"chains":["one","relay","JP"],"upload":123,"download":0}]}`,
		`{"connections":[{"id":"a","metadata":{"sourceIP":"192.0.2.5","network":"tcp","destinationPort":"443"},"chains":["one","relay","JP"],"upload":456,"download":700}]}`,
	} {
		events, err := snapshot([]byte(raw), now+int64(i*5))
		if err != nil {
			t.Fatal(err)
		}
		if err = s.put(events); err != nil {
			t.Fatal(err)
		}
	}
	var chain, ip string
	var first, seen, start, upload, download, port int64
	err := s.db.QueryRow(`SELECT e.ts,t.seen,t.started,c.chain,c.upload,t.download,c.destination_ip,c.source_port
 FROM events e JOIN event_transport t USING(id) JOIN event_context c USING(id) WHERE e.id='conn:a'`).Scan(&first, &seen, &start, &chain, &upload, &download, &ip, &port)
	if err != nil {
		t.Fatal(err)
	}
	if first != now || seen != now+5 || start != 1767225600 || chain != `["one","relay","JP"]` || upload != 456 || download != 700 || ip != "203.0.113.1" || port != 51000 {
		t.Fatal(first, seen, start, chain, upload, download, ip, port)
	}
}

func TestPassiveReasonIsStructured(t *testing.T) {
	e, ok := parseLog([]byte(`{"type":"warning","payload":"[TCP] dial JP (match Match/) 192.0.2.9:1234 --> [2001:db8::5]:443 error: dial tcp 10.0.0.1:443: i/o timeout https://u:p@example.org/key?secret=xyz Bearer PRIVATE"}`), "x", time.Now().Unix())
	if !ok {
		t.Fatal("missing error")
	}
	s := newTestApp(t).store
	if err := s.put([]Event{e}); err != nil {
		t.Fatal(err)
	}
	var reason, ip string
	if err := s.db.QueryRow("SELECT reason,destination_ip FROM event_context WHERE id='x'").Scan(&reason, &ip); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reason, "i/o timeout") || strings.ContainsAny(reason, "@?") || strings.Contains(reason, "PRIVATE") || strings.Contains(reason, "10.0.0.1") || ip != "2001:db8::5" {
		t.Fatal(reason, ip)
	}
}

func TestFrameAtomicityAndRetention(t *testing.T) {
	s, p := fixtureStore(t)
	now := time.Now().Unix()
	old := now - 8*86400
	if _, err := s.db.Exec(`INSERT INTO events(id,domain,kind,ts) VALUES('old','old.example','connection',?);
 INSERT INTO event_context(id,captured,run,has_download) VALUES('old',?,'prior',0);
 INSERT INTO collection_marks(ts,run,version,stream,state,records) VALUES(?,'prior','old','connections','frame',1);
 CREATE TRIGGER reject_context BEFORE INSERT ON event_context BEGIN SELECT RAISE(ABORT,'fixture'); END;`, old, old, old); err != nil {
		t.Fatal(err)
	}
	event := Event{ID: "new", Kind: "connection", Domain: "new.example", Time: now, Chain: []string{"edge", "JP"}}
	m := collectionMark{At: now, Stream: "connections", State: "frame", Records: 1}
	if err := s.record(m, []Event{event}); err == nil {
		t.Fatal("failed context must roll back the entire frame")
	}
	var count int
	if err := s.db.QueryRow(`SELECT (SELECT count(*) FROM events WHERE id='new')+(SELECT count(*) FROM event_transport WHERE id='new')+(SELECT count(*) FROM collection_marks WHERE run!='prior')`).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if _, err := s.db.Exec("DROP TRIGGER reject_context"); err != nil {
		t.Fatal(err)
	}
	if err := s.record(m, []Event{event}); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT (SELECT count(*) FROM event_context WHERE id='old')+(SELECT count(*) FROM events WHERE id='old')+(SELECT count(*) FROM collection_marks WHERE run='prior')`).Scan(&count); err != nil || count != 0 {
		t.Fatal("orphaned historical rows", count, err)
	}
	if r := queryResult(t, p, "coverage"); r["coverage"].(object)["failed_writes"] != float64(1) {
		t.Fatal(r)
	}
}
