//go:build linux

package collector

import "testing"

func TestContainerCaddyfileConcreteSites(t *testing.T) {
	routes := parseCaddyfile("container-id", `https://admin.example.com, http://internal.example.com {
 reverse_proxy app:8080
}
*.example.com {
}`)
	if len(routes) != 2 || routes[0].Hostname != "admin.example.com" || !routes[0].TLSEnabled || routes[0].EntryPoint != "443" || routes[1].Hostname != "internal.example.com" || routes[1].TLSEnabled {
		t.Fatalf("routes=%#v", routes)
	}
}
