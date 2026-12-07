//go:build linux

package collector

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"strconv"
	"strings"
	"time"

	"github.com/miaonex/noderivo/agent/internal/endpoint"
	"github.com/miaonex/noderivo/internal/protocol"
)

type ingressProbeCache struct {
	result  protocol.TLSProbeResult
	checked time.Time
}

func probeIngressTLS(sources []protocol.IngressSource, docker protocol.DockerModule, dialer endpoint.Dialer, cache map[string]ingressProbeCache) {
	containers := map[string]protocol.Container{}
	if docker.Success && docker.Data != nil {
		for _, c := range docker.Data.Containers {
			containers[c.ContainerID] = c
		}
	}
	remaining := 4
	now := time.Now().UTC()
	for si := range sources {
		source := &sources[si]
		if source.Status != "complete" && source.Status != "partial" {
			continue
		}
		for ri := range source.Routes {
			route := &source.Routes[ri]
			if !route.TLSEnabled {
				route.TLS = &protocol.TLSProbeResult{Status: "unsupported", ErrorCode: "HTTP_ONLY_OR_TLS_UNCONFIRMED"}
				continue
			}
			hostname := route.Hostname
			if hostname == "" && len(route.Domains) == 1 {
				hostname = route.Domains[0]
			}
			if concreteHostname(hostname) == "" || hostname != concreteHostname(hostname) {
				route.TLS = &protocol.TLSProbeResult{Status: "unsupported", ErrorCode: "HOSTNAME_UNCERTAIN"}
				continue
			}
			port := routeTLSListenPort(*route)
			if port == 0 {
				route.TLS = &protocol.TLSProbeResult{Status: "unsupported", ErrorCode: "LISTENER_UNCERTAIN"}
				continue
			}
			target := protocol.ServiceEndpoint{Port: port}
			if source.Instance == "host" {
				if !routeHostLoopbackTarget(*route) {
					route.TLS = &protocol.TLSProbeResult{Status: "unsupported", ErrorCode: "HOST_LISTENER_NOT_LOCAL"}
					continue
				}
				target.Type = "tcp"
				target.Host = "127.0.0.1"
			} else {
				c, ok := containers[source.Instance]
				if !ok || !c.DetailsComplete || !strings.EqualFold(c.State, "running") {
					route.TLS = &protocol.TLSProbeResult{Status: "unknown", ErrorCode: "CONTAINER_NOT_CURRENT"}
					continue
				}
				if dialer.NetNSSocket == "" {
					route.TLS = &protocol.TLSProbeResult{Status: "unsupported", ErrorCode: "NETNS_HELPER_UNAVAILABLE"}
					continue
				}
				listening := false
				for _, ep := range c.TCPEndpoints {
					if ep.Port == port && ep.Source == "listening" {
						listening = true
						break
					}
				}
				if !listening {
					route.TLS = &protocol.TLSProbeResult{Status: "unknown", ErrorCode: "LISTENER_NOT_CONFIRMED"}
					continue
				}
				target.Type = "docker"
				target.ContainerID = c.ContainerID
			}
			key := source.Source + ":" + source.Instance + ":" + route.EntryPoint + ":" + hostname + ":" + strconv.Itoa(port)
			if cached, ok := cache[key]; ok && now.Sub(cached.checked) < 15*time.Minute {
				copy := cached.result
				route.TLS = &copy
				continue
			}
			if remaining == 0 {
				route.TLS = &protocol.TLSProbeResult{Status: "unknown", ErrorCode: "PROBE_DEFERRED"}
				continue
			}
			remaining--
			result := runIngressTLSProbe(dialer, target, hostname)
			cache[key] = ingressProbeCache{result: result, checked: now}
			route.TLS = &result
		}
	}
	for key, item := range cache {
		if now.Sub(item.checked) > time.Hour {
			delete(cache, key)
		}
	}
}

func routeTLSListenPort(route protocol.IngressRoute) int {
	if len(route.Listeners) == 0 {
		return 0
	}
	port := nginxListenPort(route.Listeners[0])
	for _, listener := range route.Listeners[1:] {
		if nginxListenPort(listener) != port {
			return 0
		}
	}
	return port
}
func routeHostLoopbackTarget(route protocol.IngressRoute) bool {
	for _, raw := range route.Listeners {
		if strings.HasPrefix(raw, ":") || strings.HasPrefix(raw, "0.0.0.0:") || strings.HasPrefix(raw, "127.0.0.1:") || raw == "443" {
			return true
		}
	}
	return false
}

func runIngressTLSProbe(dialer endpoint.Dialer, target protocol.ServiceEndpoint, hostname string) protocol.TLSProbeResult {
	result := protocol.TLSProbeResult{Status: "unknown", CheckedAt: time.Now().UTC(), NetworkView: "host-loopback"}
	if target.Type == "docker" {
		result.NetworkView = "container-netns"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, err := dialer.Dial(ctx, target)
	if err != nil {
		result.ErrorCode = "CONNECT_FAILED"
		return result
	}
	defer conn.Close()
	if address := conn.RemoteAddr(); address != nil {
		result.ConnectAddress = address.String()
	}
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	// The raw handshake is followed by explicit x509.Verify. This preserves
	// validity dates even when the chain is untrusted or the name is wrong.
	client := tls.Client(conn, &tls.Config{ServerName: hostname, InsecureSkipVerify: true, MinVersion: tls.VersionTLS12})
	if err := client.HandshakeContext(ctx); err != nil {
		result.Status = "error"
		result.ErrorCode = "TLS_HANDSHAKE_FAILED"
		return result
	}
	certs := client.ConnectionState().PeerCertificates
	roots, err := x509.SystemCertPool()
	if err != nil {
		roots = nil
	}
	checked := evaluateIngressCertificate(certs, hostname, roots, time.Now().UTC())
	result.Status = checked.Status
	result.ErrorCode = checked.ErrorCode
	result.ExpiresAt = checked.ExpiresAt
	result.DaysRemaining = checked.DaysRemaining
	return result
}
