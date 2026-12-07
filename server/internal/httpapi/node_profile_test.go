package httpapi

import (
	"strings"
	"testing"

	"github.com/miaonex/noderivo/internal/protocol"
	"github.com/miaonex/noderivo/server/internal/domain"
)

func TestInferNodeRolesUsesObservedResources(t *testing.T) {
	services := []domain.Service{{Name: "postgres", Type: "postgres", Status: "RUNNING"}}
	containers := []domain.Container{
		{Name: "noderivo-server", Image: "noderivo/server:dev", State: "running"},
		{Name: "caddy", Image: "caddy:2", State: "running", Ports: []protocol.Port{{Protocol: "tcp", ContainerPort: 443, HostPort: 443}}},
	}
	roles := inferNodeRoles(services, containers, nil, nil)
	want := map[string]bool{"traffic-ingress": true, "controller": true, "database": true}
	for _, role := range roles {
		delete(want, role.key)
	}
	if len(want) != 0 {
		t.Fatalf("missing inferred roles: %#v", want)
	}
	if !protectedRole[roles[0].key] {
		t.Fatalf("expected first inferred role to be protected: %#v", roles[0])
	}
}

func TestHostedResourcesDeduplicatesKnownComponents(t *testing.T) {
	containers := []domain.Container{
		{Name: "caddy-a", Image: "caddy:2", State: "running"},
		{Name: "caddy-b", Image: "caddy:2", State: "running"},
	}
	resources := hostedResources(nil, containers, nil, nil)
	if len(resources) != 1 || resources[0].Name != "Caddy" {
		t.Fatalf("unexpected hosted resources: %#v", resources)
	}
}

func TestInferNodeRolesFromSystemdServices(t *testing.T) {
	services := []domain.SystemService{{Name: "caddy", State: "running"}, {Name: "hysteria", State: "running"}}
	roles := inferNodeRoles(nil, nil, nil, services)
	want := map[string]bool{"traffic-ingress": true, "network-gateway": true}
	for _, role := range roles {
		delete(want, role.key)
	}
	if len(want) != 0 {
		t.Fatalf("missing systemd inferred roles: %#v", want)
	}
	resources := hostedResources(nil, nil, nil, services)
	if len(resources) != 2 {
		t.Fatalf("unexpected systemd hosting: %#v", resources)
	}
}

func TestImpactSeparatesKnownAndUnknownRisk(t *testing.T) {
	roles := []domain.NodeRole{{Key: "database", State: "suggested", Evidence: []string{"发现 PostgreSQL"}}}
	containers := []domain.Container{{State: "running", Ports: []protocol.Port{{HostIP: "0.0.0.0", HostPort: 5432, ContainerPort: 5432}}}}
	impact := assessImpact(roles, nil, containers, nil, nil)
	if impact.Risk != "CRITICAL" {
		t.Fatalf("risk = %s", impact.Risk)
	}
	if len(impact.Known) < 2 || len(impact.Unknowns) == 0 {
		t.Fatalf("incomplete impact: %#v", impact)
	}
}

func TestImpactIncludesDiscoveredIngressAndRemovesProxyUnknown(t *testing.T) {
	routes := []domain.IngressRoute{
		{Source: "caddy", Domains: []string{"deck.example.com"}, Listeners: []string{":443"}, Upstreams: []string{"127.0.0.1:8080"}},
		{Source: "caddy", Domains: []string{"deck.example.com"}, Listeners: []string{":80"}},
	}
	impact := assessImpact(nil, nil, nil, nil, routes)
	if impact.Risk != "CRITICAL" || len(impact.Known) != 1 || !strings.Contains(impact.Known[0].Label, "deck.example.com") {
		t.Fatalf("missing ingress impact: %#v", impact)
	}
	for _, unknown := range impact.Unknowns {
		if strings.Contains(unknown, "反向代理") {
			t.Fatalf("proxy relationship still unknown: %#v", impact.Unknowns)
		}
	}
}

func TestHostedResourcesGroupsAndDeduplicatesInfrastructure(t *testing.T) {
	services := []domain.Service{{Name: "postgres", Type: "postgres", Status: "RUNNING", RuntimeType: "docker"}}
	projects := []domain.ComposeProject{{Name: "sample-postgresql", Status: "RUNNING"}, {Name: "example-app", Status: "RUNNING", ContainerCount: 2}}
	resources := hostedResources(services, nil, projects, []domain.SystemService{{Name: "postgresql", State: "running"}})
	if len(resources) != 2 {
		t.Fatalf("resources not deduplicated: %#v", resources)
	}
	if resources[0].Name != "example-app" || resources[0].Category != "application" || resources[1].Name != "PostgreSQL" || resources[1].Category != "data" {
		t.Fatalf("unexpected resource grouping: %#v", resources)
	}
}
