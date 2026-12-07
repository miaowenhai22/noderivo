package collector

import (
	"sort"
	"strings"

	"github.com/miaonex/noderivo/internal/protocol"
)

// One certificate belongs to a proxy listener and SNI hostname. Multiple
// routers on that same endpoint keep their route identities as evidence but
// produce one current TLS result and one stable problem key.
func consolidateIngressRoutes(source *protocol.IngressSource) {
	byEndpoint := map[string]*protocol.IngressRoute{}
	var legacy []protocol.IngressRoute
	for _, route := range source.Routes {
		if route.Hostname == "" || route.EntryPoint == "" {
			legacy = append(legacy, route)
			continue
		}
		key := ingressKey(source.Source, source.Instance, route.Hostname, route.EntryPoint)
		if current := byEndpoint[key]; current != nil {
			current.TLSEnabled = current.TLSEnabled || route.TLSEnabled
			current.RouteID = mergeIngressStrings(current.RouteID, route.RouteID)
			current.Upstreams = mergeIngressSlices(current.Upstreams, route.Upstreams)
			current.Listeners = mergeIngressSlices(current.Listeners, route.Listeners)
			continue
		}
		copy := route
		copy.Key = key
		copy.Instance = source.Instance
		byEndpoint[key] = &copy
	}
	var keys []string
	for key := range byEndpoint {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		legacy = append(legacy, *byEndpoint[key])
	}
	source.Routes = legacy
}
func mergeIngressStrings(a, b string) string {
	values := strings.Split(a, ",")
	values = append(values, b)
	seen := map[string]bool{}
	var out []string
	for _, v := range values {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}
func mergeIngressSlices(a, b []string) []string {
	return uniqueSorted(append(append([]string{}, a...), b...))
}
