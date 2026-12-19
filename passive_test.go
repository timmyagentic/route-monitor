package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"route-monitor/internal/routebridge"
	"testing"
	"time"
)

func TestNoAmbientCorrectionProbe(t *testing.T) {
	e, _, _, clock := correctionFixture(t, "auto")
	e.bridge = correctionBridgeFunc(func(_ context.Context, q routebridge.Request) (routebridge.Response, error) {
		t.Fatalf("ambient bridge request %s", q.Operation)
		return routebridge.Response{}, nil
	})
	for range 5 {
		if _, err := e.Step(context.Background()); err != nil {
			t.Fatal(err)
		}
		*clock = clock.Add(time.Minute)
	}
}

// Simulate one operator click for older state machine tests. Background Step
// alone must never spend a probe, even with full automatic publishing enabled.
func operatorStep(e *correctionEngine) (bool, error) {
	ctx := context.Background()
	done, err := e.Step(ctx)
	if done || err != nil || e.store.correctionPaused() {
		return done, err
	}
	c, err := e.store.correctionDue(e.now().Unix(), "")
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, e.manualRound(ctx, c.Fault.Domain, c.ID, c.State, c.Next)
}

func TestUpgradeRequiresExplicitCorrectionOptIn(t *testing.T) {
	for _, mode := range []string{"", "off", "auto", "observe"} {
		cfg := CorrectionConfig{Mode: mode}
		if got := cfg.effective().Mode; got != "off" {
			t.Fatal(mode, got)
		}
	}
	cfg := CorrectionConfig{Enabled: true, Mode: "auto"}
	if cfg.effective().Mode != "auto" {
		t.Fatal("opt-in disabled")
	}
}

func TestSingleRoundRequiresAuthenticatedIntentAndNeverReplays(t *testing.T) {
	e, b, r, clock := correctionFixture(t, "auto")
	a := newTestApp(t)
	a.store = e.store
	a.correction = e
	a.sessions["fixture"] = time.Now().Add(time.Hour)
	for _, k := range []string{"storage", "connections", "logs"} {
		a.states[k] = Health{Connected: true}
	}
	a.lastFrame["connections"] = time.Now().Unix()
	handler := a.handler()
	submit := func(c Correction, auth bool, origin string) int {
		data, _ := json.Marshal(map[string]any{"domain": c.Fault.Domain, "id": c.ID, "state": c.State, "next": c.Next})
		req := httptest.NewRequest("POST", "http://localhost:9780/api/correction/probe", bytes.NewReader(data))
		req.Header.Set("Origin", origin)
		if auth {
			req.AddCookie(&http.Cookie{Name: "route_session", Value: "fixture"})
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w.Code
	}
	step := func() Correction {
		t.Helper()
		if _, err := e.Step(context.Background()); err != nil {
			t.Fatal(err)
		}
		c, err := e.store.correction("api.example.com")
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	first := step()
	const origin = "http://localhost:9780"
	if first.State != "queued" || submit(first, false, origin) != 401 || submit(first, true, "http://evil.example") != 403 {
		t.Fatal("missing user intent")
	}
	if submit(first, true, origin) != 200 || submit(first, true, origin) != 409 {
		t.Fatal("wrong first round handling")
	}
	next := step()
	if next.State != "confirming" || submit(next, true, origin) != 409 {
		t.Fatal("early confirmation")
	}
	*clock = clock.Add(31 * time.Second)
	if step().State != "confirming" || r.publishes != 0 || submit(next, true, origin) != 200 {
		t.Fatal("confirmation must be manual")
	}
	step()
	c := step()
	if c.State != "verifying" || r.publishes != 1 || b.applyCalls != 1 {
		t.Fatal(c.State)
	}
	reopenCorrectionStore(t, e)
	a.store = e.store
	for range 3 {
		*clock = clock.Add(time.Minute)
		if step().VerificationAttempts != 0 {
			t.Fatal("auto verification")
		}
	}
	if submit(c, true, origin) != 200 || step().State != "watching" {
		t.Fatal("manual verification failed")
	}
}
