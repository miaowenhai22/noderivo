package collector

import (
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"strconv"
	"strings"

	"github.com/miaonex/noderivo/internal/protocol"
)

func extractCaddyRoutes(config map[string]any) []protocol.IngressRoute {
	apps, _ := config["apps"].(map[string]any)
	httpApp, _ := apps["http"].(map[string]any)
	servers, _ := httpApp["servers"].(map[string]any)
	out := make([]protocol.IngressRoute, 0)
	for serverName, rawServer := range servers {
		server, _ := rawServer.(map[string]any)
		listeners := stringSlice(server["listen"])
		_, tlsConfigured := server["tls_connection_policies"]
		routes, _ := server["routes"].([]any)
		for routeIndex, rawRoute := range routes {
			route, _ := rawRoute.(map[string]any)
			domains := collectCaddyHosts(route)
			if len(domains) == 0 {
				continue
			}
			upstreams := collectCaddyUpstreams(route)
			redirects := collectCaddyRedirects(route)
			for _, raw := range domains {
				host := concreteHostname(raw)
				if host == "" {
					continue
				}
				for _, listener := range listeners {
					port := nginxListenPort(listener)
					if port == 0 {
						continue
					}
					routeID := serverName + "#" + strconv.Itoa(routeIndex)
					keyMaterial := strings.Join([]string{routeID, host, listener}, "\x00")
					digest := sha256.Sum256([]byte(keyMaterial))
					out = append(out, protocol.IngressRoute{Key: hex.EncodeToString(digest[:16]), Source: "caddy", RouteID: routeID, Hostname: host, EntryPoint: strconv.Itoa(port), TLSEnabled: tlsConfigured, Domains: []string{host}, Listeners: []string{listener}, Upstreams: upstreams, Redirects: redirects})
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

func collectCaddyRedirects(value any) []string {
	out := make([]string, 0)
	walkJSON(value, func(object map[string]any) {
		if object["handler"] != "static_response" && object["handler"] != "redir" {
			return
		}
		status, _ := object["status_code"].(float64)
		if status < 300 || status >= 400 {
			return
		}
		headers, _ := object["headers"].(map[string]any)
		location, _ := headers["Location"].([]any)
		for _, item := range location {
			if target, ok := item.(string); ok && target != "" {
				out = append(out, target)
			}
		}
	})
	return uniqueSorted(out)
}

func collectCaddyHosts(value any) []string {
	out := make([]string, 0)
	walkJSON(value, func(object map[string]any) {
		matches, _ := object["match"].([]any)
		for _, rawMatch := range matches {
			matcher, _ := rawMatch.(map[string]any)
			out = append(out, stringSlice(matcher["host"])...)
		}
	})
	return uniqueSorted(out)
}

func collectCaddyUpstreams(value any) []string {
	out := make([]string, 0)
	walkJSON(value, func(object map[string]any) {
		if object["handler"] != "reverse_proxy" {
			return
		}
		upstreams, _ := object["upstreams"].([]any)
		for _, rawUpstream := range upstreams {
			upstream, _ := rawUpstream.(map[string]any)
			if dial, ok := upstream["dial"].(string); ok && dial != "" {
				out = append(out, dial)
			}
		}
	})
	return uniqueSorted(out)
}

func walkJSON(value any, visit func(map[string]any)) {
	switch current := value.(type) {
	case map[string]any:
		visit(current)
		for _, child := range current {
			walkJSON(child, visit)
		}
	case []any:
		for _, child := range current {
			walkJSON(child, visit)
		}
	}
}

func stringSlice(value any) []string {
	raw, _ := value.([]any)
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if text, ok := item.(string); ok && text != "" {
			out = append(out, text)
		}
	}
	return uniqueSorted(out)
}

func uniqueSorted(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	sort.Strings(out)
	return out
}
