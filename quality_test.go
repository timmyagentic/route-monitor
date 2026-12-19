package main

import (
	"context"
	"go.yaml.in/yaml/v3"
	"strings"
	"testing"
	"time"
)

func TestIsolatedQualityPaths(t *testing.T) {
	cfg := qualityConfig{Location: "test", Exit: "exit", ExpectedIP: "1.1.1.1", Interface: "en0", Relays: []string{"hop"}}
	profile := `tun: {enable: true}
secret: unrelated
proxies:
  - {name: exit, type: vless, server: 1.1.1.1, dialer-proxy: original}
  - {name: hop, type: trojan, server: 8.8.8.8}
  - {name: original, type: trojan, server: 9.9.9.9}
`
	paths, b, e := loadPaths(context.Background(), cfg, []byte(profile))
	if e != nil || len(paths) != 2 || paths[0].Fingerprint == paths[1].Fingerprint || strings.Contains(string(b), "original") || strings.Contains(string(b), "unrelated") {
		t.Fatal(e)
	}
	var out struct {
		Proxies   []map[string]any
		Listeners []map[string]any
	}
	if yaml.Unmarshal(b, &out) != nil || len(out.Listeners) != 2 || len(out.Proxies) != 3 || out.Proxies[0]["dialer-proxy"] != nil || out.Proxies[2]["dialer-proxy"] != out.Proxies[1]["name"] {
		t.Fatal("wrong path")
	}
	for _, l := range out.Listeners {
		if l["listen"] != "127.0.0.1" {
			t.Fatal("non-loopback listener")
		}
	}
	for _, bad := range []string{"exit", "missing", "hop"} {
		cfg.Relays = []string{"hop", bad}
		if _, _, err := loadPaths(context.Background(), cfg, []byte(profile)); err == nil {
			t.Fatal("accepted", bad)
		}
	}
}
func TestQualityTraceAndHistory(t *testing.T) {
	for body, want := range map[string]string{"ip=1.1.1.1\n": "ok", "ip=8.8.8.8": "wrong_exit", "login": "unverified"} {
		if got := traceStatus(200, []byte(body), "1.1.1.1"); got != want {
			t.Fatal(got)
		}
	}
	dir := t.TempDir()
	now := time.Now().Unix()
	var rows []observation
	for i := 1; i <= 100; i++ {
		rows = append(rows, observation{At: now, Status: "ok", Total: int64(i)})
	}
	rows = append(rows, observation{At: now, Status: "timeout"}, observation{At: now, Status: "wrong_exit", Revision: "new"}, observation{At: now - 100*86400, Status: "ok"})
	if e := recordQuality(dir, rows); e != nil {
		t.Fatal(e)
	}
	s, e := qualitySummary(dir, time.Hour)
	if e != nil || len(s) != 2 || s[0].Attempts != 101 || s[0].Timeouts != 1 || *s[0].P95 != 95 || *s[0].P99 != 99 || s[1].P50 != nil {
		t.Fatal(e, s)
	}
}
func TestCorrectionDiagnosticsDistinctFromCollection(t *testing.T) {
	a := newTestApp(t)
	now := time.Now()
	h, err := diagnose(a.store.db, "auto", now)
	if err != nil || h.Discovery != "no_evidence" {
		t.Fatal(err, h)
	}
	for i, ts := range []int64{now.Unix(), now.Unix() - 8*86400} {
		if _, err := a.store.db.Exec("INSERT INTO correction_probes VALUES(?, 'example.org', ?, ?, 'failed')", i, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	h, err = diagnose(a.store.db, "auto", now)
	if err != nil || h.Discovery != "failed" || h.Failed != 1 || h.Completed != 0 {
		t.Fatal(err, h)
	}
}
