//go:build linux

package collector

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"

	"github.com/miaonex/noderivo/internal/protocol"
)

// collectHAProxyIngress reads the small, declarative host-to-backend map used
// by the shared gateway. It intentionally reports only host and target
// metadata; it never sends the gateway configuration itself.
func collectHAProxyIngress() protocol.IngressModule {
	paths := []string{"/opt/platform-ingress/haproxy.cfg", "/etc/haproxy/haproxy.cfg"}
	var content string
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err == nil {
			content = string(data)
			break
		}
	}
	if content == "" {
		return protocol.IngressModule{ModuleState: protocol.ModuleState{ErrorCode: "HAPROXY_CONFIG_UNAVAILABLE"}}
	}

	backendTarget := map[string]string{}
	currentBackend := ""
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 2 && fields[0] == "backend" {
			currentBackend = fields[1]
			continue
		}
		if currentBackend != "" && len(fields) >= 3 && fields[0] == "server" {
			backendTarget[currentBackend] = fields[2]
		}
		if len(fields) > 0 && fields[0] == "frontend" {
			currentBackend = ""
		}
	}

	hostsByACL := map[string][]string{}
	backendByACL := map[string]string{}
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 6 && fields[0] == "acl" && fields[2] == "hdr(host)" && fields[3] == "-i" {
			hostsByACL[fields[1]] = uniqueSorted(fields[4:])
		}
		if len(fields) >= 4 && fields[0] == "use_backend" && fields[2] == "if" {
			backendByACL[fields[3]] = fields[1]
		}
	}
	routes := make([]protocol.IngressRoute, 0)
	for acl, domains := range hostsByACL {
		target := backendTarget[backendByACL[acl]]
		if target == "" || len(domains) == 0 {
			continue
		}
		material := strings.Join(domains, "\x00") + "\x01" + target
		digest := sha256.Sum256([]byte(material))
		routes = append(routes, protocol.IngressRoute{Key: hex.EncodeToString(digest[:16]), Source: "haproxy", Domains: domains, Listeners: []string{":8080"}, Upstreams: []string{target}})
	}
	return protocol.IngressModule{ModuleState: protocol.ModuleState{Success: true, Complete: true}, Data: &protocol.IngressSnapshot{Routes: routes}}
}
