package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.yaml.in/yaml/v3"
	"route-monitor/internal/routebridge"
)

// A local experiment has a fixed exit and a bounded set of optional first hops.
// The experiment never imports production listeners, rules or controller access.
type qualityConfig struct {
	Profile, Core, Interface, Resolver, Exit, ExpectedIP, Location string
	Relays                                                         []string
}
type pathSpec struct {
	Relay       string
	Port        int
	Fingerprint string
}

func loadPaths(ctx context.Context, c qualityConfig, data []byte) ([]pathSpec, []byte, error) {
	var profile struct {
		Proxies []map[string]any `yaml:"proxies"`
	}
	if yaml.Unmarshal(data, &profile) != nil {
		return nil, nil, errors.New("invalid profile")
	}
	if !routebridge.PublicIP(net.ParseIP(c.ExpectedIP)) || c.Exit == "" || c.Interface == "" || c.Location == "" || len(c.Relays) > 6 {
		return nil, nil, errors.New("invalid path settings")
	}
	nodes := map[string]map[string]any{}
	for _, p := range profile.Proxies {
		name, _ := p["name"].(string)
		if nodes[name] != nil {
			return nil, nil, errors.New("duplicate proxy")
		}
		nodes[name] = p
	}
	exit := nodes[c.Exit]
	if exit == nil || exit["server"] != c.ExpectedIP {
		return nil, nil, errors.New("expected a fixed-IP exit")
	}
	// Do not import an implicit relay for the direct baseline.
	delete(exit, "dialer-proxy")
	proxies := []any{}
	listeners := []any{}
	paths := []pathSpec{}
	var reservations []net.Listener
	defer func() {
		for _, l := range reservations {
			l.Close()
		}
	}()
	used := map[string]bool{}
	for i, relay := range append([]string{""}, c.Relays...) {
		if used[relay] || relay == c.Exit {
			return nil, nil, errors.New("duplicate hop")
		}
		used[relay] = true
		outbound := maps.Clone(exit)
		name := fmt.Sprintf("quality-%d", i)
		outbound["name"] = name
		var first map[string]any
		if relay != "" {
			first = nodes[relay]
			if first == nil || first["dialer-proxy"] != nil {
				return nil, nil, errors.New("missing or nested relay")
			}
			first = maps.Clone(first)
			first["name"] = name + "-via"
			server, _ := first["server"].(string)
			if net.ParseIP(server) == nil {
				if !routebridge.ValidDomain(server) || net.ParseIP(c.Resolver) == nil {
					return nil, nil, errors.New("explicit DNS server required")
				}
				resolver := net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, network, net.JoinHostPort(c.Resolver, "53"))
				}}
				addrs, e := resolver.LookupIP(ctx, "ip4", server)
				if e != nil || len(addrs) == 0 {
					return nil, nil, errors.New("relay DNS unavailable")
				}
				if first["sni"] == nil && first["type"] == "trojan" {
					first["sni"] = server
				}
				first["server"] = addrs[0].String()
			}
			if !routebridge.PublicIP(net.ParseIP(fmt.Sprint(first["server"]))) {
				return nil, nil, errors.New("nonpublic relay address")
			}
			proxies = append(proxies, first)
			outbound["dialer-proxy"] = first["name"]
		}
		proxies = append(proxies, outbound)
		l, e := net.Listen("tcp4", "127.0.0.1:0")
		if e != nil {
			return nil, nil, e
		}
		port := l.Addr().(*net.TCPAddr).Port
		reservations = append(reservations, l)
		listeners = append(listeners, map[string]any{"name": name, "type": "mixed", "listen": "127.0.0.1", "port": port, "proxy": name, "udp": false})
		// Only hash routing metadata. Passwords and keys never enter the revision.
		revision := routebridge.Hash([]any{c.Interface, exit["type"], exit["server"], exit["port"], first["type"], first["server"], first["port"]})
		paths = append(paths, pathSpec{relay, port, revision})
	}
	blob, err := yaml.Marshal(map[string]any{"interface-name": c.Interface, "listeners": listeners, "proxies": proxies, "rules": []string{"MATCH,REJECT"}, "allow-lan": false, "log-level": "info"})
	return paths, blob, err
}

type observation struct {
	At       int64  `json:"at"`
	Location string `json:"location"`
	Exit     string `json:"exit"`
	Relay    string `json:"relay"`
	Revision string `json:"revision"`
	Host     string `json:"host"`
	Status   string `json:"status"`
	Code     int    `json:"code"`
	TLS      int64  `json:"tlsReadyMs"`
	First    int64  `json:"firstByteMs"`
	Stage    string `json:"stage"`
	Total    int64  `json:"totalMs"`
}

func measure(ctx context.Context, c qualityConfig, p pathSpec, host string) observation {
	start := time.Now()
	sample := observation{At: start.Unix(), Location: c.Location, Exit: c.Exit, Relay: p.Relay, Revision: p.Fingerprint, Host: host, Status: "transport_error"}
	proxy := url.URL{Scheme: "http", Host: "127.0.0.1:" + strconv.Itoa(p.Port)}
	client := http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(&proxy), DisableKeepAlives: true}, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://"+host+"/cdn-cgi/trace", nil)
	var tlsTime, first atomic.Int64
	req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		TLSHandshakeDone: func(_ tls.ConnectionState, e error) {
			if e == nil {
				tlsTime.Store(time.Since(start).Milliseconds())
			}
		},
		GotFirstResponseByte: func() { first.Store(time.Since(start).Milliseconds()) },
	}))
	res, e := client.Do(req)
	if e == nil {
		defer res.Body.Close()
		sample.Code = res.StatusCode
		var b []byte
		b, e = io.ReadAll(io.LimitReader(res.Body, 4097))
		if e == nil {
			sample.Status = traceStatus(res.StatusCode, b, c.ExpectedIP)
		}
	}
	if os.IsTimeout(e) || errors.Is(e, context.DeadlineExceeded) {
		sample.Status = "timeout"
	}
	sample.TLS = tlsTime.Load()
	sample.First = first.Load()
	sample.Total = time.Since(start).Milliseconds()
	switch {
	case sample.First > 0:
		sample.Stage = "response"
	case sample.TLS > 0:
		sample.Stage = "waiting_for_headers"
	default:
		sample.Stage = "before_tls_ready"
	}
	return sample
}
func traceStatus(code int, b []byte, expected string) string {
	if code != 200 {
		return "http_error"
	}
	if len(b) > 4096 {
		return "unverified"
	}
	for _, s := range strings.Split(string(b), "\n") {
		if ip, ok := strings.CutPrefix(s, "ip="); ok && net.ParseIP(ip) != nil {
			if net.ParseIP(ip).Equal(net.ParseIP(expected)) {
				return "ok"
			}
			return "wrong_exit"
		}
	}
	return "unverified"
}

func qualityOnce(ctx context.Context, file, dir string) error {
	var c qualityConfig
	data, e := os.ReadFile(file)
	if e != nil || json.Unmarshal(data, &c) != nil || !filepath.IsAbs(c.Core) || !filepath.IsAbs(c.Profile) {
		return errors.New("invalid quality config")
	}
	data, e = os.ReadFile(c.Profile)
	if e != nil {
		return e
	}
	paths, blob, e := loadPaths(ctx, c, data)
	if e != nil {
		return e
	}
	stage, e := os.MkdirTemp("", "route-quality-")
	if e != nil {
		return e
	}
	defer os.RemoveAll(stage)
	cmd := exec.CommandContext(ctx, c.Core, "-d", stage, "-f", "/dev/stdin")
	cmd.Stdin = bytes.NewReader(blob)
	pipe, e := cmd.StdoutPipe()
	if e != nil {
		return e
	}
	cmd.Stderr = cmd.Stdout
	if e = cmd.Start(); e != nil {
		return e
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	ready := make(chan bool, 1)
	go func() {
		scanner := bufio.NewScanner(pipe)
		found := map[int]bool{}
		for scanner.Scan() {
			line := scanner.Text()
			for i, p := range paths {
				if strings.Contains(line, fmt.Sprintf("[quality-%d]", i)) && strings.Contains(line, fmt.Sprintf("proxy listening at: 127.0.0.1:%d", p.Port)) {
					found[i] = true
				}
			}
			if len(found) == len(paths) {
				ready <- true
				io.Copy(io.Discard, pipe)
				return
			}
		}
		ready <- false
	}()
	select {
	case ok := <-ready:
		if !ok {
			return errors.New("quality core failed")
		}
	case <-time.After(6 * time.Second):
		return errors.New("quality core startup timed out")
	case <-ctx.Done():
		return ctx.Err()
	}
	// Let the child finish its listener setup before the first measurement.
	time.Sleep(150 * time.Millisecond)
	results := make([]observation, len(paths)*2)
	var wg sync.WaitGroup
	for i, p := range paths {
		wg.Go(func() {
			for j, host := range []string{"www.cloudflare.com", "chatgpt.com"} {
				results[2*i+j] = measure(ctx, c, p, host)
			}
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if e = recordQuality(dir, results); e != nil {
		return e
	}
	return json.NewEncoder(os.Stdout).Encode(results)
}
