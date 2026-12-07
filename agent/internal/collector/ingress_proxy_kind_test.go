//go:build linux

package collector

import "testing"

func TestProxyExecutableKindDoesNotExposeCommand(t *testing.T) {
	if got := proxyExecutableKind([]string{"/docker-entrypoint.sh"}, []string{"nginx", "-g", "daemon off;"}); got != "nginx" {
		t.Fatalf("kind=%s", got)
	}
	if got := proxyExecutableKind([]string{"/usr/bin/caddy"}, []string{"run"}); got != "caddy" {
		t.Fatalf("kind=%s", got)
	}
	if got := proxyExecutableKind([]string{"/bin/sh"}, []string{"-c", "nginx"}); got != "" {
		t.Fatalf("untrusted shell kind=%s", got)
	}
}

func TestProxyConfigPathRequiresExplicitAllowedPath(t *testing.T) {
	if got := proxyConfigPath("caddy", []string{"caddy"}, []string{"run", "--config", "/etc/caddy/config.json"}); got != "/etc/caddy/config.json" {
		t.Fatalf("config=%s", got)
	}
	if got := proxyConfigPath("caddy", []string{"caddy"}, []string{"run", "--config", "/run/secrets/private.key"}); got != "unsupported" {
		t.Fatalf("unsafe config=%s", got)
	}
	if got := proxyConfigPath("nginx", nil, []string{"nginx", "-c", "/etc/nginx/custom.conf"}); got != "/etc/nginx/custom.conf" {
		t.Fatalf("config=%s", got)
	}
}
