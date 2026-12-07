package collector

import "testing"

func TestTraefikFileProviderHosts(t *testing.T) {
	dynamic := []byte("http:\n  routers:\n    api:\n      rule: Host(`api.example.com`) || HostRegexp(`{subdomain:[a-z]+}.example.com`)\n      entryPoints: [websecure]\n      tls: {}\n      service: api\n")
	static := []byte("entryPoints:\n  websecure:\n    address: ':443'\n")
	routes, err := parseTraefikConfig("container-id", "dynamic.yml", dynamic, static)
	if err != nil || len(routes) != 1 || routes[0].Hostname != "api.example.com" || !routes[0].TLSEnabled || routes[0].Listeners[0] != ":443" {
		t.Fatalf("routes=%#v err=%v", routes, err)
	}
}

func TestTraefikLabelRoutesUseStaticPort(t *testing.T) {
	labels := map[string]string{"traefik.http.routers.api.rule": "Host(`api.example.com`)", "traefik.http.routers.api.entrypoints": "websecure", "traefik.http.routers.api.tls": "true"}
	files := map[string][]byte{"/etc/traefik/traefik.yml": []byte("entryPoints:\n  websecure:\n    address: ':8443'\n")}
	routes := parseTraefikLabels("container", labels, files)
	if len(routes) != 1 || routes[0].Listeners[0] != ":8443" || !routes[0].TLSEnabled {
		t.Fatalf("routes=%#v", routes)
	}
}

func TestTraefikUnknownEntrypointStillDiscoversHost(t *testing.T) {
	routes, err := parseTraefikConfig("container", "dynamic.yml", []byte("http:\n  routers:\n    api:\n      rule: Host(`api.example.com`)\n      tls: false\n"), nil)
	if err != nil || len(routes) != 1 || routes[0].Hostname != "api.example.com" || routes[0].TLSEnabled || len(routes[0].Listeners) != 0 {
		t.Fatalf("routes=%#v err=%v", routes, err)
	}
}
