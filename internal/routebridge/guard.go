package routebridge

import (
	"maps"
	"slices"
	"strings"
)

// The ShellCrash generator mirrors exact proxy domains in a sorted DNS set.
// Only allow the corresponding membership change. All other settings, including
// the DNS policy itself, selectors, device rules and dialers, stay identical.
func sameSettings(before, after map[string]any, domain, action string) bool {
	a, b := nonRules(before), nonRules(after)
	if Hash(a) == Hash(b) {
		return true
	}
	if action != "PROXY" && action != "REMOVE" {
		return false
	}
	strip := func(cfg map[string]any) ([]string, bool) {
		providers, _ := cfg["rule-providers"].(map[string]any)
		entry, _ := providers["sc-proxy-domains"].(map[string]any)
		if entry["type"] != "inline" || entry["behavior"] != "domain" {
			return nil, false
		}
		payload, err := stringRules(entry["payload"])
		if err != nil || !slices.IsSorted(payload) {
			return nil, false
		}
		copyProviders := maps.Clone(providers)
		meta := maps.Clone(entry)
		delete(meta, "payload")
		copyProviders["sc-proxy-domains"] = meta
		cfg["rule-providers"] = copyProviders
		return payload, true
	}
	x, ok := strip(a)
	if !ok {
		return false
	}
	y, ok := strip(b)
	if !ok || Hash(a) != Hash(b) {
		return false
	}
	if action == "REMOVE" {
		x, y = y, x
	}
	return !slices.Contains(x, domain) && inserted(x, y, domain)
}

func inserted(before, after []string, item string) bool {
	if len(after) != len(before)+1 {
		return false
	}
	i := 0
	for i < len(before) && before[i] == after[i] {
		i++
	}
	return after[i] == item && slices.Equal(before[i:], after[i+1:])
}

func exactChange(before, after []string, domain, action, proxy string) bool {
	prefix := "DOMAIN," + domain + ","
	switch action {
	case "PROXY":
		return inserted(before, after, prefix+proxy)
	case "DIRECT":
		return inserted(before, after, prefix+"DIRECT")
	case "REMOVE":
		return inserted(after, before, prefix+proxy) || inserted(after, before, prefix+"DIRECT")
	}
	return false
}

// A specific outbound in the subscription is a routing constraint. Do not
// shadow it with a higher-priority automatic DIRECT or Proxies rule.
func pinnedTarget(rules []string, domain string) bool {
	for _, rule := range rules {
		parts, err := splitRule(rule)
		if err != nil || len(parts) < 3 || parts[2] == "DIRECT" || parts[2] == "Proxies" {
			continue
		}
		kind, v := parts[0], strings.ToLower(parts[1])
		if kind == "DOMAIN" && domain == v || kind == "DOMAIN-SUFFIX" && (domain == v || strings.HasSuffix(domain, "."+v)) || kind == "DOMAIN-KEYWORD" && strings.Contains(domain, v) {
			return true
		}
	}
	return false
}
