package main

import (
	"context"
	"net/http"
	"time"
)

type routerWidgetSnapshot struct {
	SampledAt int64           `json:"sampledAt"`
	Router    string          `json:"router"`
	Core      bool            `json:"core"`
	Monitor   string          `json:"monitor"`
	Google    string          `json:"google,omitempty"`
	YouTube   string          `json:"youtube,omitempty"`
	Activity  *widgetActivity `json:"activity,omitempty"`
}

// Use only chains in the latest connection frame. Concurrent devices can
// use different exits, so never present one observed leaf as the selector.
func observedNode(events []Event, group string) string {
	var node string
	for _, ev := range events {
		if ev.Node == "" {
			continue
		}
		for _, hop := range ev.Chain {
			if hop != group {
				continue
			}
			if node != "" && node != ev.Node {
				return "多个出口"
			}
			node = ev.Node
		}
	}
	return node
}
func (a *App) widgetStatus(w http.ResponseWriter, r *http.Request) {
	if !loopbackCaller(r) || r.Header.Get("X-Route-Monitor-Widget") != "1" {
		http.NotFound(w, r)
		return
	}
	now := time.Now()
	s := routerWidgetSnapshot{Router: "unavailable", Monitor: "degraded"}
	a.mu.Lock()
	s.SampledAt = a.lastFrame["connections"]
	if a.states["connections"].Connected && s.SampledAt > 0 && now.Unix()-s.SampledAt <= 30 {
		s.Router = "online"
		s.Core = true
		s.Google, s.YouTube = a.googleNode, a.youtubeNode
	}
	a.mu.Unlock()
	if a.collectionHealthy(now) {
		s.Monitor = "healthy"
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	if activity, err := a.store.widgetActivity(ctx, now, a.cfg.Correction.Mode); err == nil {
		s.Activity = &activity
	}
	reply(w, s)
}
