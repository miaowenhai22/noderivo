package collector

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/miaonex/noderivo/internal/protocol"
)

func concreteHostname(raw string) string {
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
	if len(host) < 4 || len(host) > 253 || strings.ContainsAny(host, "*$:{}()/\\ ") || net.ParseIP(host) != nil || !strings.Contains(host, ".") {
		return ""
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) < 1 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return ""
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return ""
			}
		}
	}
	return host
}

func ingressKey(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:16])
}

// nginxTokens retains directive boundaries and braces, but never copies raw
// configuration to the report. Quoted values and comments are handled here.
func nginxTokens(input string) []string {
	var out []string
	var word strings.Builder
	quote := rune(0)
	escape := false
	comment := false
	flush := func() {
		if word.Len() > 0 {
			out = append(out, word.String())
			word.Reset()
		}
	}
	for _, r := range input {
		if comment {
			if r == '\n' {
				comment = false
			}
			continue
		}
		if escape {
			word.WriteRune(r)
			escape = false
			continue
		}
		if r == '\\' {
			escape = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				word.WriteRune(r)
			}
			continue
		}
		if r == '\'' || r == '"' {
			quote = r
			continue
		}
		if r == '#' {
			comment = true
			flush()
			continue
		}
		if unicode.IsSpace(r) {
			flush()
			continue
		}
		if r == '{' || r == '}' || r == ';' {
			flush()
			out = append(out, string(r))
			continue
		}
		word.WriteRune(r)
	}
	flush()
	return out
}

func parseNginxConfig(instance, configName, input string) []protocol.IngressRoute {
	tokens := nginxTokens(input)
	var routes []protocol.IngressRoute
	depth := 0
	serverDepth := -1
	index := 0
	var names, listeners, upstreams []string
	tlsPorts := map[int]bool{}
	var directive []string
	finish := func() {
		if serverDepth < 0 {
			return
		}
		if len(listeners)==0 {listeners=[]string{":80"}}
		for _, raw := range names {
			host := concreteHostname(raw)
			if host == "" {
				continue
			}
			for _, listener := range listeners {
				port := nginxListenPort(listener)
				if port == 0 {
					continue
				}
				route := protocol.IngressRoute{Source: "nginx", Instance: instance, RouteID: configName + "#" + strconv.Itoa(index), Hostname: host, EntryPoint: strconv.Itoa(port), Domains: []string{host}, Listeners: []string{listener}, Upstreams: uniqueSorted(upstreams)}
				if tlsPorts[port] {
					route.TLSEnabled = true
				}
				route.Key = ingressKey("nginx", instance, route.RouteID, host, route.EntryPoint)
				routes = append(routes, route)
			}
		}
		names = nil
		listeners = nil
		upstreams = nil
		tlsPorts = map[int]bool{}
	}
	for i := 0; i < len(tokens); i++ {
		t := tokens[i]
		switch t {
		case "{":
			if len(directive) > 0 && directive[0] == "server" && serverDepth < 0 {
				serverDepth = depth + 1
				index++
				names = nil
				listeners = nil
				upstreams = nil
				tlsPorts = map[int]bool{}
			}
			directive = nil
			depth++
		case "}":
			if serverDepth == depth {
				finish()
				serverDepth = -1
			}
			directive = nil
			if depth > 0 {
				depth--
			}
		case ";":
			if serverDepth >= 0 && len(directive) > 1 && directive[0] == "proxy_pass" {
				if target := safeNginxUpstream(directive[1]); target != "" {
					upstreams = append(upstreams, target)
				}
			}
			if serverDepth >= 0 && depth == serverDepth && len(directive) > 1 {
				switch directive[0] {
				case "server_name":
					names = append(names, directive[1:]...)
				case "listen":
					listener := directive[1]
					listeners = append(listeners, listener)
					port := nginxListenPort(listener)
					for _, arg := range directive[2:] {
						if arg == "ssl" && port > 0 {
							tlsPorts[port] = true
						}
					}
				}
			}
			directive = nil
		default:
			directive = append(directive, t)
		}
	}
	return routes
}

func nginxListenPort(value string) int {
	value = strings.TrimSpace(value)
	if value == "" || strings.HasPrefix(value, "unix:") {
		return 0
	}
	if value == "*" {
		return 80
	}
	if strings.HasPrefix(value, "[") {
		_, p, e := net.SplitHostPort(value)
		if e == nil {
			value = p
		}
	}
	if i := strings.LastIndexByte(value, ':'); i >= 0 {
		value = value[i+1:]
	}
	port, e := strconv.Atoi(value)
	if e != nil {
		if value == "" {
			return 80
		}
		return 0
	}
	if port < 1 || port > 65535 {
		return 0
	}
	return port
}

func safeNginxUpstream(raw string) string {
	if len(raw) > 255 || strings.ContainsAny(raw, "$ ") {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User != nil || parsed.Host == "" || parsed.Scheme != "http" && parsed.Scheme != "https" {
		return ""
	}
	return parsed.Scheme + "://" + parsed.Host
}
