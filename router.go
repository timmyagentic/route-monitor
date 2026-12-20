package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gorilla/websocket"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type Router struct {
	Base, Secret string
	Client       *http.Client
}

func newRouter(base, secret string) *Router {
	return &Router{base, secret, &http.Client{Timeout: 12 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}
func (r *Router) get(ctx context.Context, path string, target any) (int, error) {
	// Every upstream request is GET. There is deliberately no generic proxy or mutation endpoint.
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, r.Base+path, nil)
	if e != nil {
		return 0, e
	}
	req.Header.Set("Authorization", "Bearer "+r.Secret)
	res, e := r.Client.Do(req)
	if e != nil {
		return 0, errors.New("路由器接口不可达")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return res.StatusCode, fmt.Errorf("路由器接口 HTTP %d", res.StatusCode)
	}
	if target != nil {
		e = json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(target)
	}
	return res.StatusCode, e
}

// subscription is the read-only part of a controller WebSocket.
type subscription interface {
	SetReadLimit(int64)
	SetReadDeadline(time.Time) error
	ReadMessage() (int, []byte, error)
	Close() error
}

func (a *App) collect(ctx context.Context, kind, path string) {
	headers := http.Header{"Authorization": []string{"Bearer " + a.router.Secret}}
	dialer := websocket.Dialer{Proxy: nil, HandshakeTimeout: 8 * time.Second, NetDialContext: (&net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}).DialContext}
	endpoint := strings.Replace(a.router.Base, "http", "ws", 1) + path
	a.follow(ctx, kind, func() (subscription, *http.Response, error) {
		return dialer.DialContext(ctx, endpoint, headers)
	})
}

// The first six waits add up to at least 61s. A single subscription can
// therefore dial at most six times in any minute, even for immediate EOF.
// Keep jitter at the cap too, so two failing streams don't retry in lockstep.
func reconnectDelay(failures int) time.Duration {
	steps := [...]time.Duration{0, 1, 2, 4, 8, 16, 30}
	if failures >= len(steps) {
		return 54*time.Second + rand.N(6*time.Second)
	}
	base := steps[failures] * time.Second
	if base == 0 {
		return 0
	}
	return base + rand.N(base/5)
}

func (a *App) follow(ctx context.Context, kind string, dial func() (subscription, *http.Response, error)) {
	failures := 0
	var lastFailureMark time.Time
	for ctx.Err() == nil {
		if delay := reconnectDelay(failures); delay > 0 {
			if err := a.store.record(collectionMark{At: time.Now().Unix(), Stream: kind, State: "retry_wait", WaitMS: delay.Milliseconds()}, nil); err != nil {
				a.health("storage", false, "采集状态写入失败")
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			if ctx.Err() != nil {
				return
			}
		}
		conn, resp, e := dial()
		if e != nil {
			if ctx.Err() != nil {
				return
			}
			failures++
			message := "连接失败，正在重试"
			switch {
			case errors.Is(e, syscall.EPERM), errors.Is(e, syscall.EACCES):
				message = "系统拒绝网络访问，正在重试"
			case errors.Is(e, syscall.ENETUNREACH), errors.Is(e, syscall.EHOSTUNREACH):
				message = "到路由器的网络不可达，正在重试"
			case errors.Is(e, syscall.ECONNREFUSED):
				message = "路由器拒绝连接，正在重试"
			}
			if resp != nil {
				message = fmt.Sprintf("HTTP %d，正在重试", resp.StatusCode)
			}
			// Preserve the outage boundary and a periodic failure mark, without
			// repeatedly writing identical failures during a prolonged outage.
			if lastFailureMark.IsZero() || time.Since(lastFailureMark) >= time.Minute {
				a.mark(kind, "connect_failed")
				lastFailureMark = time.Now()
			}
			a.health(kind, false, message)
			continue
		}
		lastFailureMark = time.Time{}
		connectedAt := time.Now()
		a.mark(kind, "connected")
		a.health(kind, true, "")
		a.readSubscription(ctx, kind, conn)
		if time.Since(connectedAt) >= time.Minute {
			failures = 0
		}
		failures++
		a.mark(kind, "disconnected")
		a.health(kind, false, "连接已断开，正在重连")
	}
}

func (a *App) readSubscription(ctx context.Context, kind string, conn subscription) {
	conn.SetReadLimit(8 << 20)
	stop := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			conn.Close()
		case <-stop:
		}
	}()
	for ctx.Err() == nil {
		if kind == "connections" {
			conn.SetReadDeadline(time.Now().Add(30 * time.Second))
		}
		_, data, e := conn.ReadMessage()
		if e != nil {
			break
		}
		started := time.Now()
		now := started.Unix()
		var events []Event
		if kind == "connections" {
			events, e = snapshot(data, now)
		} else {
			v, ok := parseLog(data, randomID(), now)
			if ok {
				events = []Event{v}
			} else {
				a.mu.Lock()
				a.unparsed++
				a.mu.Unlock()
				a.mark(kind, "unparsed")
				continue
			}
		}
		if e != nil {
			a.mark(kind, "unparsed")
			a.health(kind, true, "部分数据无法解析")
			if len(events) == 0 {
				continue
			}
		}
		mark := collectionMark{At: now, Stream: kind, State: "frame", Records: len(events), Bytes: len(data), ParseUS: time.Since(started).Microseconds()}
		if kind == "connections" {
			a.mu.Lock()
			open := a.states["logs"].Connected
			a.mu.Unlock()
			mark.LogsOpen = &open
		}
		if e = a.store.record(mark, events); e != nil {
			a.health("storage", false, "数据库写入失败")
			continue
		}
		a.health("storage", true, "")
		a.mu.Lock()
		a.lastFrame[kind] = now
		if kind == "connections" {
			a.googleNode = observedNode(events, "Google")
			a.youtubeNode = observedNode(events, "YouTube")
		}
		a.mu.Unlock()
		a.publish()
		a.wakeAuto()
	}
	close(stop)
	conn.Close()
}

func (a *App) safeTarget(ctx context.Context, domain string) error {
	if domain == "" || domainName(domain) != domain {
		return errors.New("只支持已观察到的完整域名")
	}
	for _, suffix := range []string{".local", ".localhost", ".lan", ".home.arpa", ".internal", ".test", ".invalid", ".onion"} {
		if strings.HasSuffix(domain, suffix) {
			return errors.New("不探测本地域名")
		}
	}
	var count int
	if e := a.store.db.QueryRow(`SELECT COUNT(*) FROM events WHERE domain=? AND ts>?`, domain, time.Now().Unix()-86400).Scan(&count); e != nil {
		return e
	}
	if count == 0 {
		return errors.New("仅可复测最近24小时实际观察到的域名")
	}
	// Check both monitor DNS and the router's real DNS answer. Fake-IP, private and
	// mixed public/private answers are rejected. Do not use an external DNS service.
	var answer struct {
		Status int `json:"Status"`
		Answer []struct {
			Type int    `json:"type"`
			Data string `json:"data"`
		} `json:"Answer"`
	}
	// DNS endpoint may be unavailable; fail closed rather than probing an unknown address.
	_, e := a.router.get(ctx, "/dns/query?name="+url.QueryEscape(domain)+"&type=A", &answer)
	if e != nil {
		return errors.New("无法检查路由器 DNS 结果，暂不探测")
	}
	if answer.Status == 3 {
		return errNXDOMAIN
	}
	if answer.Status != 0 {
		return errors.New("路由器 DNS 查询失败，已跳过探测")
	}
	n := 0
	for _, rr := range answer.Answer {
		if rr.Type == 1 || rr.Type == 28 {
			n++
			if !publicIP(net.ParseIP(rr.Data)) {
				return errors.New("路由器解析含非公网地址，已跳过探测")
			}
		}
	}
	if n == 0 {
		return errors.New("路由器未返回可验证公网地址")
	}
	lookup := a.lookupIP
	if lookup == nil {
		lookup = net.DefaultResolver.LookupIPAddr
	}
	ips, e := lookup(ctx, domain)
	if e != nil || len(ips) == 0 {
		return errors.New("无法确认公开目标地址，暂不探测")
	}
	for _, ip := range ips {
		if !publicIP(ip.IP) {
			return errors.New("解析含非公网地址，已跳过探测")
		}
	}
	return nil
}
func publicIP(ip net.IP) bool {
	if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return false
	}
	for _, s := range []string{"0.0.0.0/8", "100.64.0.0/10", "198.18.0.0/15", "192.0.0.0/24", "192.0.2.0/24", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "2001:db8::/32"} {
		_, block, _ := net.ParseCIDR(s)
		if block.Contains(ip) {
			return false
		}
	}
	return true
}

type proxyInfo struct {
	Type string   `json:"type"`
	Now  string   `json:"now"`
	All  []string `json:"all"`
}

func (r *Router) proxies(ctx context.Context) (map[string]proxyInfo, int, error) {
	var p struct {
		Proxies map[string]proxyInfo `json:"proxies"`
	}
	status, err := r.get(ctx, "/proxies", &p)
	return p.Proxies, status, err
}

func (a *App) nodes(ctx context.Context) (map[string]string, error) {
	proxies, _, e := a.router.proxies(ctx)
	if e != nil {
		return nil, e
	}
	out := map[string]string{"DIRECT": "DIRECT"}
	for _, route := range []string{"JP", "HK"} {
		v, ok := proxies[route]
		if !ok || v.Type != "Selector" || v.Now == "" {
			return nil, fmt.Errorf("%s 必须是手动选择组", route)
		}
		node, ok := proxies[v.Now]
		if !ok || node.Now != "" || node.Type == "Direct" || node.Type == "Reject" || node.Type == "Selector" || node.Type == "URLTest" || node.Type == "Fallback" || node.Type == "LoadBalance" {
			return nil, fmt.Errorf("%s 当前不是可独立测试的代理节点", route)
		}
		out[route] = v.Now
	}
	return out, nil
}
func (a *App) runProbe(ctx context.Context, domain string, nodes map[string]string, origin string) (err error) {
	defer a.releaseProbe()
	batch := randomID()
	if err = a.store.startTrace(batch, domain, origin, time.Now().Unix()); err != nil {
		return err
	}
	var samples, responses atomic.Int32
	if _, err = a.store.db.Exec(`INSERT INTO probe_batches(batch,domain,samples,state,started) VALUES(?,?,?,'running',?)`, batch, domain, probeSamples, time.Now().Unix()); err != nil {
		return err
	}
	defer func() {
		state := "completed"
		if err != nil {
			state = "failed"
		}
		if ctx.Err() != nil {
			state = "interrupted"
		}
		_, e := a.store.db.Exec(`UPDATE probe_batches SET state=?,finished=? WHERE batch=?`, state, time.Now().Unix(), batch)
		if logErr := a.store.endTrace(batch, state, "", int(samples.Load()), int(responses.Load())); e == nil {
			e = logErr
		}
		if err == nil {
			err = e
		}
		a.publish()
	}()
	var wg sync.WaitGroup
	var once sync.Once
	// One domain at a time. Its three independent routes run concurrently, with two sequential samples each.
	for _, route := range []string{"DIRECT", "JP", "HK"} {
		wg.Go(func() {
			for round := 0; round < probeSamples; round++ {
				if ctx.Err() != nil {
					once.Do(func() { err = ctx.Err() })
					return
				}
				p := Probe{Time: time.Now().Unix(), Batch: batch, Domain: domain, Route: route, Node: nodes[route], Status: "failed"}
				var result struct {
					Delay int `json:"delay"`
				}
				path := "/proxies/" + url.PathEscape(p.Node) + "/delay?timeout=" + strconv.Itoa(7000) + "&url=" + url.QueryEscape("https://"+domain+"/")
				status, e := a.router.get(ctx, path, &result)
				samples.Add(1)
				if e == nil && result.Delay > 0 {
					responses.Add(1)
					p.Status = "reachable"
					p.Delay = result.Delay
				} else if status != 503 && status != 504 {
					p.Status = "unknown"
				}
				if _, e = a.store.db.Exec(`INSERT INTO probes VALUES(?,?,?,?,?,?,?)`, p.Time, p.Batch, p.Domain, p.Route, p.Node, p.Status, p.Delay); e != nil {
					a.health("storage", false, "复测记录写入失败")
					once.Do(func() { err = errors.New("复测记录写入失败") })
					return
				}
				a.publish()
			}
		})
	}
	wg.Wait()
	return err
}
