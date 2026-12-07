package collector

import "testing"

func TestNginxConcreteHostsAndTLS(t *testing.T) {
	config := `http { server { listen 80; server_name api.example.com *.example.com $dynamic; } server { listen 443 ssl; server_name api.example.com; } }`
	routes := parseNginxConfig("host", "/etc/nginx/nginx.conf", config)
	if len(routes) != 2 {
		t.Fatalf("routes=%#v", routes)
	}
	if routes[0].Hostname != "api.example.com" || routes[0].TLSEnabled || !routes[1].TLSEnabled || routes[1].EntryPoint != "443" {
		t.Fatalf("routes=%#v", routes)
	}
}

func TestNginxUpstreamOmitsCredentialsAndVariables(t *testing.T) {
	routes := parseNginxConfig("host", "nginx.conf", `server { listen 443 ssl; server_name api.example.com; location / { proxy_pass http://backend:8080/path; } location /secret { proxy_pass http://user:password@secret:8080; } location /dynamic { proxy_pass http://$backend; } }`)
	if len(routes) != 1 || len(routes[0].Upstreams) != 1 || routes[0].Upstreams[0] != "http://backend:8080" {
		t.Fatalf("routes=%#v", routes)
	}
}
