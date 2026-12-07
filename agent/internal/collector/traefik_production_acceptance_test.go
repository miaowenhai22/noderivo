package collector

import (
	"os"
	"testing"
)

// Run with two operator-supplied read-only Swarm Config snapshots. The fixture
// paths stay outside the repository and are never logged or committed.
func TestTraefikOperatorConfigAcceptance(t *testing.T) {
	dynamicPath, staticPath := os.Getenv("NODERIVO_TEST_TRAEFIK_DYNAMIC"), os.Getenv("NODERIVO_TEST_TRAEFIK_STATIC")
	if dynamicPath == "" || staticPath == "" {
		t.Skip("set operator Traefik config fixture paths")
	}
	dynamic, err := os.ReadFile(dynamicPath)
	if err != nil {
		t.Fatal(err)
	}
	static, err := os.ReadFile(staticPath)
	if err != nil {
		t.Fatal(err)
	}
	routes, err := parseTraefikConfig("operator-instance", "dynamic.yml", dynamic, static)
	if err != nil {
		t.Fatal(err)
	}
	domains := map[string]bool{}
	tlsCount := 0
	for _, route := range routes {
		if route.Hostname != "" {
			domains[route.Hostname] = true
		}
		if route.TLSEnabled && len(route.Listeners) == 1 {
			tlsCount++
		}
	}
	if len(domains) == 0 || tlsCount == 0 {
		t.Fatalf("operator config yielded %d concrete domains and %d checkable TLS routes", len(domains), tlsCount)
	}
	t.Logf("operator config yielded %d concrete domains and %d checkable TLS routes", len(domains), tlsCount)
}
