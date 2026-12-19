package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWidgetStatusUsesRouterSelectionsAndRequiresLocalWidget(t *testing.T) {
	const secret = "fixture-router-bearer"
	var reads atomic.Int32
	var broken atomic.Bool
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/proxies" || r.Header.Get("Authorization") != "Bearer "+secret {
			t.Errorf("unexpected request to router: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		reads.Add(1)
		if broken.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"proxies":{
			"Google":{"type":"Selector","now":"Asia","all":["Asia"]},
			"Asia":{"type":"URLTest","now":"Tokyo 01","all":["Tokyo 01"]},
			"YouTube":{"type":"Selector","now":"Singapore 02","all":["Singapore 02"]},
			"Tokyo 01":{"type":"Shadowsocks"},
			"Singapore 02":{"type":"Shadowsocks"}
		}}`)
	}))
	defer router.Close()

	app := newTestApp(t)
	app.router = newRouter(router.URL, secret)
	// Keep the ICMP leg in-process without contacting a real router.
	app.cfg.Router = ""
	app.states = map[string]Health{
		"connections": {Connected: true}, "logs": {Connected: true}, "storage": {Connected: true},
	}
	app.lastFrame = map[string]int64{"connections": time.Now().Unix()}
	handler := app.handler()

	request := func(remote string, withHeader bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "http://127.0.0.1:9780/widget/status", nil)
		r.RemoteAddr = remote
		if withHeader {
			r.Header.Set("X-Route-Monitor-Widget", "1")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	for _, w := range []*httptest.ResponseRecorder{
		request("192.168.31.5:40000", true),
		request("127.0.0.1:40000", false),
	} {
		if w.Code != http.StatusNotFound {
			t.Fatalf("widget endpoint responded to a non-widget request with %d", w.Code)
		}
	}
	if reads.Load() != 0 {
		t.Fatal("rejected requests still contacted the router")
	}

	readSnapshot := func(w *httptest.ResponseRecorder) routerWidgetSnapshot {
		t.Helper()
		var snapshot routerWidgetSnapshot
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &snapshot) != nil {
			t.Fatalf("bad widget response: %d %s", w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), secret) || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("unexpected credential or cache behavior")
		}
		return snapshot
	}
	snapshot := readSnapshot(request("127.0.0.1:40000", true))
	if snapshot.Google != "Tokyo 01" || snapshot.YouTube != "Singapore 02" || !snapshot.Core {
		t.Fatalf("wrong router selections: %+v", snapshot)
	}
	if snapshot.Router != "online" || snapshot.Latency != nil || snapshot.Monitor != "healthy" {
		t.Fatalf("wrong reachability or health: %+v", snapshot)
	}
	if snapshot.SampledAt == 0 {
		t.Fatal("snapshot has no observation time")
	}

	broken.Store(true)
	app.lastFrame["connections"] = time.Now().Add(-time.Minute).Unix()
	snapshot = readSnapshot(request("[::1]:40000", true))
	if snapshot.Google != "" || snapshot.YouTube != "" || snapshot.Core ||
		snapshot.Router != "online" || snapshot.Monitor != "degraded" {
		t.Fatalf("router authentication failure reported as fresh data: %+v", snapshot)
	}
}

func TestWidgetNodeRejectsAmbiguousSelections(t *testing.T) {
	proxies := map[string]proxyInfo{
		"cycle":   {Type: "Selector", Now: "cycle", All: []string{"cycle"}},
		"balance": {Type: "LoadBalance", Now: "node", All: []string{"node"}},
		"invalid": {Type: "Selector", Now: "node", All: []string{"other"}},
		"node":    {Type: "Shadowsocks"},
	}
	for _, group := range []string{"cycle", "balance", "invalid", "missing"} {
		if got := selectedWidgetNode(proxies, group); got != "" {
			t.Errorf("%s resolved to %q", group, got)
		}
	}
}

func TestWidgetGatewayPingReportsOnlyMeasuredLatency(t *testing.T) {
	online := parseGatewayPing("round-trip min/avg/max/stddev = 0.1/0.5/0.9/0.4 ms\n")
	if online.state != "online" || online.latency == nil || *online.latency != 0.5 {
		t.Fatalf("unexpected result: %+v", online)
	}
	noReply := parseGatewayPing("1 packets transmitted, 0 packets received, 100.0% packet loss\n")
	if noReply.state != "noReply" || noReply.latency != nil {
		t.Fatalf("unexpected result: %+v", noReply)
	}
	failed := parseGatewayPing("")
	if failed.state != "unavailable" || failed.latency != nil {
		t.Fatalf("unexpected result: %+v", failed)
	}
}

func TestWidgetActivitySeparatesConnectionsErrorsAndHandledDomains(t *testing.T) {
	app := newTestApp(t)
	now := time.Now()
	stamp := now.Unix()
	rows := []Event{
		{ID: "direct", Domain: "handled.example", Source: "192.0.2.1", Kind: "connection", Route: "DIRECT", Time: stamp - 12},
		{ID: "hk", Domain: "pending.example", Source: "192.0.2.1", Kind: "connection", Route: "HK", Time: stamp - 11},
		{ID: "jp", Domain: "pending.example", Source: "192.0.2.2", Kind: "connection", Route: "JP", Time: stamp - 10},
		{ID: "unknown", Domain: "", Source: "", Kind: "connection", Route: "", Time: stamp - 9},
		{ID: "handled-error", Domain: "handled.example", Source: "192.0.2.3", Kind: "error", Route: "DIRECT", Error: "连接超时", Time: stamp - 2},
		{ID: "pending-error", Domain: "pending.example", Source: "192.0.2.3", Kind: "error", Route: "HK", Error: "DNS 解析错误", Time: stamp - 1},
		{ID: "old", Domain: "past.example", Source: "192.0.2.3", Kind: "error", Route: "JP", Time: stamp - 86401},
	}
	if err := app.store.put(rows); err != nil {
		t.Fatal(err)
	}
	db := app.store.db
	if _, err := db.Exec(`UPDATE domain_handling SET handled_revision=error_revision WHERE domain='handled.example'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO correction_cases(domain,id,state,next_at,updated,body) VALUES
		('pending.example','case-a','confirming',?,?,'{}'),
		('handled.example','case-b','attention',0,?,'{}');
		INSERT INTO correction_probes (id,domain,started,finished,status) VALUES
		('probe-a','pending.example',?,?,'completed')`, stamp+10, stamp, stamp, stamp-5, stamp-1); err != nil {
		t.Fatal(err)
	}
	got, err := app.store.widgetActivity(context.Background(), now, "auto")
	if err != nil {
		t.Fatal(err)
	}
	if got.Connections != 4 || got.Errors != 2 || got.Pending != 1 || got.Sources != 2 {
		t.Fatalf("wrong activity: %+v", got)
	}
	if got.Direct != 1 || got.HongKong != 1 || got.Japan != 1 || got.Other != 1 {
		t.Fatalf("wrong connection distribution: %+v", got)
	}
	if got.LastError == nil || got.LastError.Class != "DNS 解析错误" || got.LastError.Route != "HK" ||
		got.LastError.Time != stamp-1 {
		t.Fatalf("wrong latest error: %+v", got.LastError)
	}
	if got.Correction.Mode != "auto" || got.Correction.Active != 1 || got.Correction.Attention != 1 || got.Correction.Probes != 1 {
		t.Fatalf("wrong correction summary: %+v", got.Correction)
	}
	encoded, err := json.Marshal(got)
	if err != nil || strings.Contains(string(encoded), ".example") || strings.Contains(string(encoded), "192.0.2.") {
		t.Fatal("widget leaked observed domains or source addresses")
	}
}
