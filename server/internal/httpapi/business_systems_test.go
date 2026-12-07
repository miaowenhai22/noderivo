package httpapi

import (
	"testing"

	"github.com/miaonex/noderivo/server/internal/domain"
)

func TestDeriveBusinessSystemsTreatsDomainsAsEntryPoints(t *testing.T) {
	nodes := []domain.Node{
		{ID: "node-1", Name: "beijing", Status: "ONLINE", Impact: domain.NodeImpact{Risk: "CRITICAL"}, IngressRoutes: []domain.IngressRoute{{Domains: []string{"www.example.com", "api.example.com"}, Upstreams: []string{"127.0.0.1:8080"}}}},
		{ID: "node-2", Name: "tokyo", Status: "ONLINE", IngressRoutes: []domain.IngressRoute{{Domains: []string{"www.example.com"}, Upstreams: []string{"127.0.0.1:8080"}}}},
	}
	systems := deriveBusinessSystems(nodes)
	if len(systems) != 2 {
		t.Fatalf("unexpected business systems: %#v", systems)
	}
	var root domain.BusinessSystem
	for _, system := range systems {
		if system.Name == "example.com" {
			root = system
		}
	}
	if len(root.Nodes) != 2 || len(root.EntryPoints) != 1 || root.NameSource != "auto" || root.Impact != "HIGH" {
		t.Fatalf("unexpected root business: %#v", root)
	}
}
