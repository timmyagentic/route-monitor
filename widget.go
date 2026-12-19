package main

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

type routerWidgetSnapshot struct {
	SampledAt int64           `json:"sampledAt"`
	Router    string          `json:"router"`
	Latency   *float64        `json:"latency,omitempty"`
	Core      bool            `json:"core"`
	Monitor   string          `json:"monitor"`
	Google    string          `json:"google,omitempty"`
	YouTube   string          `json:"youtube,omitempty"`
	Activity  *widgetActivity `json:"activity,omitempty"`
}

func (a *App) widgetStatus(w http.ResponseWriter, r *http.Request) {
	// The gallery needs only a local aggregate. The header prevents a simple
	// cross-origin browser request from invoking probes.
	if !loopbackCaller(r) || r.Header.Get("X-Route-Monitor-Widget") != "1" {
		http.NotFound(w, r)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	ping := make(chan gatewayProbe, 1)
	go func() { ping <- probeGateway(ctx, a.cfg.Router) }()
	proxies, status, err := a.router.proxies(ctx)
	gateway := <-ping
	now := time.Now()
	snapshot := routerWidgetSnapshot{
		SampledAt: now.Unix(),
		Router:    gateway.state,
		Latency:   gateway.latency,
		Core:      err == nil && proxies != nil,
		Monitor:   "degraded",
	}
	// A controller reply establishes LAN reachability even when ICMP is filtered.
	if status != 0 {
		snapshot.Router = "online"
	}
	if a.collectionHealthy(now) {
		snapshot.Monitor = "healthy"
	}
	if snapshot.Core {
		snapshot.Google = selectedWidgetNode(proxies, "Google")
		snapshot.YouTube = selectedWidgetNode(proxies, "YouTube")
	}
	historyCtx, stopHistory := context.WithTimeout(r.Context(), time.Second)
	defer stopHistory()
	if activity, err := a.store.widgetActivity(historyCtx, now, a.cfg.Correction.Mode); err == nil {
		snapshot.Activity = &activity
	}
	reply(w, snapshot)
}

func selectedWidgetNode(proxies map[string]proxyInfo, group string) string {
	if proxies[group].All == nil {
		return ""
	}
	visited := make(map[string]bool)
	for name := group; !visited[name]; {
		visited[name] = true
		proxy, ok := proxies[name]
		if !ok || proxy.Type == "" {
			return ""
		}
		if proxy.Type == "LoadBalance" {
			return ""
		}
		if proxy.All == nil {
			switch proxy.Type {
			case "Selector", "URLTest", "Fallback", "Relay":
				return ""
			case "Direct":
				return "直连"
			case "Reject", "RejectDrop":
				return "拒绝"
			default:
				return name
			}
		}
		if proxy.Now == "" || !slices.Contains(proxy.All, proxy.Now) {
			return ""
		}
		name = proxy.Now
	}
	return ""
}

type gatewayProbe struct {
	state   string
	latency *float64
}

func probeGateway(ctx context.Context, address string) gatewayProbe {
	u, err := url.Parse(address)
	if err != nil {
		return gatewayProbe{state: "unavailable"}
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil {
		return gatewayProbe{state: "unavailable"}
	}
	var cmd *exec.Cmd
	if ip.To4() != nil {
		cmd = exec.CommandContext(ctx, "/sbin/ping", "-n", "-c", "1", "-W", "750", ip.String())
	} else {
		cmd = exec.CommandContext(ctx, "/sbin/ping6", "-n", "-c", "1", ip.String())
	}
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	output, _ := cmd.Output()
	return parseGatewayPing(string(output))
}

func parseGatewayPing(output string) gatewayProbe {
	for line := range strings.SplitSeq(output, "\n") {
		if !strings.HasPrefix(line, "round-trip ") {
			continue
		}
		_, stats, ok := strings.Cut(line, " = ")
		fields := strings.Split(stats, "/")
		if ok && len(fields) > 2 {
			if latency, err := strconv.ParseFloat(fields[1], 64); err == nil {
				return gatewayProbe{state: "online", latency: &latency}
			}
		}
	}
	if strings.Contains(output, ", 0 packets received") {
		return gatewayProbe{state: "noReply"}
	}
	return gatewayProbe{state: "unavailable"}
}
