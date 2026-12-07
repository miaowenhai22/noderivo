package collector

import (
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/miaonex/noderivo/internal/protocol"
	"gopkg.in/yaml.v3"
)

var traefikHostCall = regexp.MustCompile(`(?i)\bHost\s*\(\s*([^)]*)\)`)
var traefikQuotedHost = regexp.MustCompile("[`\"']([^`\"']+)[`\"']")

func parseTraefikConfig(instance, name string, dynamic, static []byte) ([]protocol.IngressRoute, error) {
	var doc struct {
		HTTP struct {
			Routers map[string]struct {
				Rule        string   `yaml:"rule"`
				EntryPoints []string `yaml:"entryPoints"`
				TLS         any      `yaml:"tls"`
				Service     string   `yaml:"service"`
			} `yaml:"routers"`
		} `yaml:"http"`
	}
	if err := yaml.Unmarshal(dynamic, &doc); err != nil {
		return nil, err
	}
	var sd struct {
		EntryPoints map[string]struct {
			Address string `yaml:"address"`
		} `yaml:"entryPoints"`
	}
	if len(static) > 0 {
		if err := yaml.Unmarshal(static, &sd); err != nil {
			return nil, err
		}
	}
	var names []string
	for k := range doc.HTTP.Routers {
		names = append(names, k)
	}
	sort.Strings(names)
	var out []protocol.IngressRoute
	for _, routerName := range names {
		router := doc.HTTP.Routers[routerName]
		if len(router.EntryPoints) == 0 {
			router.EntryPoints = []string{""}
		}
		hosts := map[string]bool{}
		for _, call := range traefikHostCall.FindAllStringSubmatch(router.Rule, -1) {
			for _, q := range traefikQuotedHost.FindAllStringSubmatch(call[1], -1) {
				if h := concreteHostname(q[1]); h != "" {
					hosts[h] = true
				}
			}
		}
		for host := range hosts {
			for _, ep := range router.EntryPoints {
				address := sd.EntryPoints[ep].Address
				port := traefikEntryPort(address)
				route := protocol.IngressRoute{Source: "traefik", Instance: instance, RouteID: name + "#" + routerName, Hostname: host, EntryPoint: ep, Domains: []string{host}, Upstreams: []string{router.Service}}
				if port > 0 {
					route.Listeners = []string{":" + strconv.Itoa(port)}
				}
				switch value := router.TLS.(type) {
				case nil:
					route.TLSEnabled = false
				case bool:
					route.TLSEnabled = value
				default:
					route.TLSEnabled = true
				}
				route.Key = ingressKey("traefik", instance, route.RouteID, host, ep)
				out = append(out, route)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func traefikEntryPort(address string) int {
	address = strings.TrimSpace(strings.SplitN(address, "/", 2)[0])
	if address == "" {
		return 0
	}
	i := strings.LastIndexByte(address, ':')
	if i < 0 {
		return 0
	}
	port, err := strconv.Atoi(address[i+1:])
	if err != nil || port < 1 || port > 65535 {
		return 0
	}
	return port
}

func parseTraefikLabels(instance string, labels map[string]string, files map[string][]byte) []protocol.IngressRoute {
	ports := map[string]int{}
	var static struct {
		EntryPoints map[string]struct {
			Address string `yaml:"address"`
		} `yaml:"entryPoints"`
	}
	for path, data := range files {
		if strings.Contains(path, "traefik.yml") || strings.Contains(path, "static") {
			if yaml.Unmarshal(data, &static) == nil {
				for name, ep := range static.EntryPoints {
					ports[name] = traefikEntryPort(ep.Address)
				}
			}
		}
	}
	const prefix = "traefik.http.routers."
	routers := map[string]bool{}
	for key := range labels {
		if strings.HasPrefix(key, prefix) {
			part := strings.TrimPrefix(key, prefix)
			if i := strings.IndexByte(part, '.'); i > 0 {
				routers[part[:i]] = true
			}
		}
	}
	var out []protocol.IngressRoute
	for router := range routers {
		base := prefix + router + "."
		rule := labels[base+"rule"]
		if rule == "" {
			continue
		}
		entrypoints := strings.Split(labels[base+"entrypoints"], ",")
		tlsEnabled := strings.EqualFold(labels[base+"tls"], "true") || labels[base+"tls.certresolver"] != ""
		hosts := map[string]bool{}
		for _, call := range traefikHostCall.FindAllStringSubmatch(rule, -1) {
			for _, q := range traefikQuotedHost.FindAllStringSubmatch(call[1], -1) {
				if host := concreteHostname(q[1]); host != "" {
					hosts[host] = true
				}
			}
		}
		for host := range hosts {
			for _, rawEP := range entrypoints {
				ep := strings.TrimSpace(rawEP)
				route := protocol.IngressRoute{Source: "traefik", Instance: instance, RouteID: "labels#" + router, Hostname: host, EntryPoint: ep, TLSEnabled: tlsEnabled, Domains: []string{host}, Upstreams: []string{labels[base+"service"]}}
				if port := ports[ep]; port > 0 {
					route.Listeners = []string{":" + strconv.Itoa(port)}
				}
				route.Key = ingressKey("traefik", instance, route.RouteID, host, ep)
				out = append(out, route)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}
