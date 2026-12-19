package routebridge

import (
	"context"
	"errors"
	"net"
	"strings"
	"time"
)

// With policy routing, ask the running resolver once per host. All exits must
// test the same validated public address. Never retry via a different resolver.
func routerAddress(ctx context.Context, runtime map[string]any, domain string) (net.IP, error) {
	var reply struct {
		Status   *int
		TC       *bool
		Question []struct {
			Name          string
			Qtype, Qclass int
		}
		Answer []struct {
			Type int
			Data string
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if !ValidDomain(domain) {
		return nil, errors.New("invalid_domain")
	}
	if err := api(ctx, runtime, "GET", "/dns/query?type=A&name="+domain, nil, &reply); err != nil {
		return nil, err
	}
	bad := errors.New("router_dns_unavailable")
	if reply.TC == nil || *reply.TC || reply.Status == nil || *reply.Status != 0 || len(reply.Question) != 1 {
		return nil, bad
	}
	q := reply.Question[0]
	if q.Qclass != 1 || q.Qtype != 1 || !strings.EqualFold(q.Name, domain+".") {
		return nil, bad
	}
	var first net.IP
	for _, record := range reply.Answer {
		if record.Type != 1 {
			continue
		}
		ip := net.ParseIP(record.Data).To4()
		if !PublicIP(ip) {
			return nil, errors.New("unsafe_address")
		}
		if first == nil {
			first = ip
		}
	}
	if first == nil {
		return nil, bad
	}
	return first, nil
}

// The isolated core only needs to resolve proxy servers. Route policies and
// rule providers belong to the production core and are never imported.
func nodeDNS(cfg map[string]any) error {
	dns := cfg["dns"].(map[string]any)
	servers, _ := dns["proxy-server-nameserver"].([]any)
	if len(servers) == 0 {
		return errors.New("router_dns_unavailable")
	}
	cfg["dns"] = map[string]any{"enable": true, "listen": "", "enhanced-mode": "redir-host", "use-system-hosts": false, "nameserver": servers, "proxy-server-nameserver": servers, "default-nameserver": dns["default-nameserver"]}
	return nil
}
