package httpapi

import (
	"net/url"
	"sort"
	"strings"

	"github.com/miaonex/noderivo/server/internal/domain"
)

// deriveBusinessSystems creates a useful business view from facts already
// discovered by the Agent. Domains are entry points; the system object is the
// stable grouping users interact with. Until a human name exists, the first
// entry point is used as an explicitly automatic display name.
func deriveBusinessSystems(nodes []domain.Node, ruleSets ...[]domain.BusinessGroupingRule) []domain.BusinessSystem {
	rules := make(map[string]domain.BusinessGroupingRule)
	if len(ruleSets) > 0 {
		for _, rule := range ruleSets[0] {
			rules[rule.EntryKey] = rule
		}
	}
	redirectTargets := make(map[string]string)
	knownDomains := make(map[string]bool)
	for _, node := range nodes {
		for _, route := range node.IngressRoutes {
			for _, host := range route.Domains {
				knownDomains[host] = true
			}
		}
	}
	for _, node := range nodes {
		for _, route := range node.IngressRoutes {
			for _, redirect := range route.Redirects {
				if host := redirectHost(redirect); knownDomains[host] {
					for _, source := range route.Domains {
						redirectTargets[source] = host
					}
				}
			}
		}
	}
	byKey := make(map[string]*domain.BusinessSystem)
	for _, node := range nodes {
		for _, route := range node.IngressRoutes {
			upstreams := uniqueSorted(route.Upstreams)
			for _, domainName := range route.Domains {
				domainName = strings.TrimSpace(domainName)
				if domainName == "" {
					continue
				}
				entryKey := route.Source + ":" + route.Key + ":" + domainName
				key := "domain:" + canonicalBusinessHost(domainName)
				if rule, ok := rules[entryKey]; ok && rule.BusinessID != "" {
					key = "manual:" + rule.BusinessID
				} else if target := redirectTargets[domainName]; target != "" {
					key = "domain:" + canonicalBusinessHost(target)
				}
				system := byKey[key]
				if system == nil {
					name, source := canonicalBusinessHost(domainName), "auto"
					if rule, ok := rules[entryKey]; ok && rule.Name != "" {
						name, source = rule.Name, "manual"
					}
					system = &domain.BusinessSystem{ID: key, Name: name, NameSource: source, Status: "HEALTHY", Domains: []string{}, EntryPoints: []domain.BusinessEntryPoint{}, Nodes: []domain.BusinessNodeRef{}, Upstreams: []string{}, Impact: "LOW"}
					byKey[key] = system
				}
				if !containsString(system.Domains, domainName) {
					system.Domains = append(system.Domains, domainName)
					system.EntryPoints = append(system.EntryPoints, domain.BusinessEntryPoint{EntryKey: entryKey, Domain: domainName, Upstreams: upstreams, Redirects: uniqueSorted(route.Redirects)})
				} else {
					for index := range system.EntryPoints {
						if system.EntryPoints[index].Domain != domainName {
							continue
						}
						system.EntryPoints[index].Upstreams = mergeStrings(system.EntryPoints[index].Upstreams, upstreams)
						system.EntryPoints[index].Redirects = mergeStrings(system.EntryPoints[index].Redirects, route.Redirects)
					}
				}
				if !containsBusinessNode(system.Nodes, node.ID) {
					system.Nodes = append(system.Nodes, domain.BusinessNodeRef{ID: node.ID, Name: node.Name, Status: node.Status})
				}
				for _, upstream := range upstreams {
					if !containsString(system.Upstreams, upstream) {
						system.Upstreams = append(system.Upstreams, upstream)
					}
				}
				if node.Status == "OFFLINE" {
					system.Status = "OFFLINE"
				} else if node.Status == "UNKNOWN" && system.Status == "HEALTHY" {
					system.Status = "UNKNOWN"
				}
				if node.Impact.Risk == "CRITICAL" && system.Impact == "LOW" {
					system.Impact = "HIGH"
				}
			}
		}
	}
	out := make([]domain.BusinessSystem, 0, len(byKey))
	for _, system := range byKey {
		sort.Slice(system.Nodes, func(i, j int) bool { return system.Nodes[i].Name < system.Nodes[j].Name })
		sort.Slice(system.EntryPoints, func(i, j int) bool { return system.EntryPoints[i].Domain < system.EntryPoints[j].Domain })
		sort.Strings(system.Domains)
		sort.Strings(system.Upstreams)
		out = append(out, *system)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func redirectHost(value string) string {
	u, err := url.Parse(value)
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(u.Hostname()))
}

func canonicalBusinessHost(value string) string {
	host := strings.ToLower(strings.TrimSpace(value))
	return strings.TrimPrefix(host, "www.")
}

func uniqueSorted(values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" && !containsString(result, value) {
			result = append(result, value)
		}
	}
	sort.Strings(result)
	return result
}

func mergeStrings(left, right []string) []string {
	return uniqueSorted(append(append([]string{}, left...), right...))
}

func containsBusinessNode(nodes []domain.BusinessNodeRef, id string) bool {
	for _, node := range nodes {
		if node.ID == id {
			return true
		}
	}
	return false
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}
