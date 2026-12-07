//go:build linux

package collector

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/miaonex/noderivo/internal/protocol"
)

func collectHostNginxIngress() protocol.IngressSource {
	const root = "/etc/nginx"
	source := protocol.IngressSource{Source: "nginx", Instance: "host", Status: "unsupported", ErrorCode: "NGINX_CONFIG_UNAVAILABLE"}
	if _, err := os.Stat(filepath.Join(root, "nginx.conf")); err != nil {
		return source
	}
	visited := map[string]bool{}
	total := 0
	partial := false
	var visit func(string, int)
	visit = func(path string, depth int) {
		if depth > 8 || len(visited) > 128 {
			partial = true
			return
		}
		canonical, err := filepath.EvalSymlinks(path)
		if err != nil {
			partial = true
			return
		}
		if canonical != root && !strings.HasPrefix(canonical, root+string(os.PathSeparator)) {
			partial = true
			return
		}
		if visited[canonical] {
			return
		}
		visited[canonical] = true
		data, err := os.ReadFile(canonical)
		if err != nil {
			partial = true
			return
		}
		total += len(data)
		if len(data) > 1<<20 || total > 4<<20 {
			partial = true
			return
		}
		source.Routes = append(source.Routes, parseNginxConfig("host", canonical, string(data))...)
		tokens := nginxTokens(string(data))
		if nginxHasServerInclude(tokens) {
			partial = true
		}
		for i := 0; i+2 < len(tokens); i++ {
			if tokens[i] != "include" || tokens[i+2] != ";" {
				continue
			}
			pattern := tokens[i+1]
			if !filepath.IsAbs(pattern) {
				pattern = filepath.Join(root, pattern)
			}
			if !strings.HasPrefix(filepath.Clean(pattern), root+string(os.PathSeparator)) {
				partial = true
				continue
			}
			matches, err := filepath.Glob(pattern)
			if err != nil {
				partial = true
				continue
			}
			for _, match := range matches {
				if info, err := os.Stat(match); err == nil && info.Mode().IsRegular() {
					visit(match, depth+1)
				}
			}
		}
	}
	visit(filepath.Join(root, "nginx.conf"), 0)
	source.Status = "complete"
	source.ErrorCode = ""
	if partial {
		source.Status = "partial"
		source.ErrorCode = "NGINX_CONFIG_PARTIAL"
	}
	return source
}

func nginxHasServerInclude(tokens []string) bool {
	depth, serverDepth := 0, -1
	var directive []string
	for _, token := range tokens {
		switch token {
		case "{":
			if len(directive) > 0 && directive[0] == "server" && serverDepth < 0 {
				serverDepth = depth + 1
			}
			depth++
			directive = nil
		case "}":
			if serverDepth == depth {
				serverDepth = -1
			}
			if depth > 0 {
				depth--
			}
			directive = nil
		case ";":
			if serverDepth >= 0 && len(directive) > 0 && directive[0] == "include" {
				return true
			}
			directive = nil
		default:
			directive = append(directive, token)
		}
	}
	return false
}
