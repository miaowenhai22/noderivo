//go:build linux

package collector

import (
	"archive/tar"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
)

const maxProxyConfig = 1 << 20

func dockerReadClient(socket string) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", socket)
	}}}
}

func dockerConfigFile(client *http.Client, containerID, path string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, "http://docker/containers/"+url.PathEscape(containerID)+"/archive?path="+url.QueryEscape(path), nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("config unavailable")
	}
	reader := tar.NewReader(io.LimitReader(resp.Body, maxProxyConfig+4096))
	hdr, err := reader.Next()
	if err != nil {
		return nil, err
	}
	if !hdr.FileInfo().Mode().IsRegular() || hdr.Size > maxProxyConfig {
		return nil, errors.New("config is not a bounded regular file")
	}
	return io.ReadAll(io.LimitReader(reader, maxProxyConfig+1))
}

type traefikServiceConfig struct {
	Spec struct {
		Labels       map[string]string `json:"Labels"`
		TaskTemplate struct {
			ContainerSpec struct {
				Labels  map[string]string `json:"Labels"`
				Configs []struct {
					ConfigID string `json:"ConfigID"`
					File     struct {
						Name string `json:"Name"`
					} `json:"File"`
				} `json:"Configs"`
			} `json:"ContainerSpec"`
		} `json:"TaskTemplate"`
	} `json:"Spec"`
}

func dockerGetBounded(client *http.Client, path string, dst any) error {
	req, err := http.NewRequest(http.MethodGet, "http://docker"+path, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return dockerAPIError{status: resp.StatusCode}
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(dst)
}

func swarmTraefikConfigs(client *http.Client, serviceID string) (map[string][]byte, error) {
	var svc traefikServiceConfig
	if err := dockerGetBounded(client, "/services/"+url.PathEscape(serviceID), &svc); err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for _, ref := range svc.Spec.TaskTemplate.ContainerSpec.Configs {
		path := ref.File.Name
		if !strings.HasPrefix(path, "/etc/traefik/") || !(strings.HasSuffix(path, ".yml") || strings.HasSuffix(path, ".yaml") || strings.HasSuffix(path, ".json")) {
			continue
		}
		var config struct {
			Spec struct {
				Data string `json:"Data"`
			} `json:"Spec"`
		}
		if err := dockerGetBounded(client, "/configs/"+url.PathEscape(ref.ConfigID), &config); err != nil {
			return nil, err
		}
		if len(config.Spec.Data) > maxProxyConfig*2 {
			return nil, errors.New("config too large")
		}
		data, err := base64.StdEncoding.DecodeString(config.Spec.Data)
		if err != nil || len(data) > maxProxyConfig {
			return nil, errors.New("invalid config")
		}
		out[path] = data
	}
	return out, nil
}

func collectDockerIngress(socket string, snapshot protocol.DockerModule) []protocol.IngressSource {
	if !snapshot.Success || snapshot.Data == nil {
		return nil
	}
	client := dockerReadClient(socket)
	defer client.Transport.(*http.Transport).CloseIdleConnections()
	var sources []protocol.IngressSource
	for _, c := range snapshot.Data.Containers {
		kind := proxyKind(c)
		if kind == "" {
			continue
		}
		source := protocol.IngressSource{Source: kind, Instance: c.ContainerID, Status: "unsupported", ErrorCode: "CONFIG_UNAVAILABLE"}
		if c.State != "running" {
			source.Status = "complete"
			source.ErrorCode = ""
			sources = append(sources, source)
			continue
		}
		if !c.DetailsComplete {
			source.Status = "failed"
			source.ErrorCode = "CONTAINER_INSPECT_FAILED"
			sources = append(sources, source)
			continue
		}
		switch kind {
		case "nginx":
			if c.ProxyConfigPath == "unsupported" {
				break
			}
			source.Routes, source.Status, source.ErrorCode = dockerNginxRoutes(client, c.ContainerID, c.ProxyConfigPath)
		case "caddy":
			if c.ProxyConfigPath == "unsupported" {
				break
			}
			configPath := c.ProxyConfigPath
			if configPath == "" {
				configPath = "/etc/caddy/Caddyfile"
			}
			data, err := dockerConfigFile(client, c.ContainerID, configPath)
			if err == nil && strings.HasSuffix(configPath, "Caddyfile") {
				source.Routes = parseCaddyfile(c.ContainerID, string(data))
				source.Status = "complete"
				source.ErrorCode = ""
				if !caddyfileComplete(string(data)) {
					source.Status = "partial"
					source.ErrorCode = "CADDY_CONFIG_PARTIAL"
				}
			} else if err == nil && strings.HasSuffix(configPath, ".json") {
				var config map[string]any
				if json.Unmarshal(data, &config) != nil {
					source.Status = "failed"
					source.ErrorCode = "CADDY_CONFIG_INVALID"
					break
				}
				source.Routes = extractCaddyRoutes(config)
				for i := range source.Routes {
					source.Routes[i].Instance = c.ContainerID
					source.Routes[i].Key = ingressKey("caddy", c.ContainerID, source.Routes[i].RouteID, source.Routes[i].Hostname, source.Routes[i].EntryPoint)
				}
				source.Status = "complete"
				source.ErrorCode = ""
			}
		case "traefik":
			files := map[string][]byte{}
			var err error
			if c.SwarmServiceID != "" {
				files, err = swarmTraefikConfigs(client, c.SwarmServiceID)
			}
			if len(files) == 0 && err == nil {
				for _, path := range []string{"/etc/traefik/traefik.yml", "/etc/traefik/dynamic.yml"} {
					if data, e := dockerConfigFile(client, c.ContainerID, path); e == nil {
						files[path] = data
					}
				}
			}
			if err == nil && len(files) > 0 {
				var static []byte
				for path, data := range files {
					if strings.Contains(path, "traefik.yml") || strings.Contains(path, "static") {
						static = data
						break
					}
				}
				source.Status = "complete"
				source.ErrorCode = ""
				for path, data := range files {
					routes, e := parseTraefikConfig(c.ContainerID, path, data, static)
					if e != nil {
						source.Status = "partial"
						source.ErrorCode = "TRAEFIK_CONFIG_PARTIAL"
						continue
					}
					source.Routes = append(source.Routes, routes...)
				}
			}
			labels := map[string]string{}
			var inspected struct {
				Config struct {
					Labels map[string]string `json:"Labels"`
				} `json:"Config"`
			}
			if dockerGetBounded(client, "/containers/"+url.PathEscape(c.ContainerID)+"/json", &inspected) == nil {
				for key, value := range inspected.Config.Labels {
					labels[key] = value
				}
			}
			if c.SwarmServiceID != "" {
				var service traefikServiceConfig
				if dockerGetBounded(client, "/services/"+url.PathEscape(c.SwarmServiceID), &service) == nil {
					for key, value := range service.Spec.Labels {
						labels[key] = value
					}
					for key, value := range service.Spec.TaskTemplate.ContainerSpec.Labels {
						labels[key] = value
					}
				}
			}
			labelRoutes := parseTraefikLabels(c.ContainerID, labels, files)
			if len(labelRoutes) > 0 {
				source.Routes = append(source.Routes, labelRoutes...)
				if source.Status == "unsupported" {
					source.Status = "partial"
					source.ErrorCode = "TRAEFIK_STATIC_CONFIG_UNAVAILABLE"
				}
			}
		}
		sources = append(sources, source)
	}
	return sources
}

func proxyKind(c protocol.Container) string {
	if c.ProxyKind != "" {
		return c.ProxyKind
	}
	name := strings.ToLower(c.Image)
	// Repository suffixes and tags are only a candidate signal; configuration
	// must still be readable before any domain becomes fresh evidence.
	for _, kind := range []string{"nginx", "caddy", "traefik"} {
		if strings.Contains(name, kind) {
			return kind
		}
	}
	return ""
}

func proxyExecutableKind(entrypoint, cmd []string) string {
	for _, parts := range [][]string{entrypoint, cmd} {
		if len(parts) == 0 {
			continue
		}
		executable := strings.ToLower(path.Base(parts[0]))
		for _, kind := range []string{"nginx", "caddy", "traefik"} {
			if executable == kind {
				return kind
			}
		}
	}
	return ""
}

func proxyConfigPath(kind string, entrypoint, cmd []string) string {
	if kind != "nginx" && kind != "caddy" {
		return ""
	}
	args := append(append([]string{}, entrypoint...), cmd...)
	for i, arg := range args {
		value := ""
		if kind == "caddy" && arg == "--config" && i+1 < len(args) {
			value = args[i+1]
		}
		if kind == "nginx" && arg == "-c" && i+1 < len(args) {
			value = args[i+1]
		}
		if kind == "caddy" && strings.HasPrefix(arg, "--config=") {
			value = strings.TrimPrefix(arg, "--config=")
		}
		if value == "" {
			continue
		}
		clean := path.Clean(value)
		root := "/etc/" + kind + "/"
		if !strings.HasPrefix(clean, root) {
			return "unsupported"
		}
		if kind == "nginx" && !strings.HasSuffix(clean, ".conf") {
			return "unsupported"
		}
		if kind == "caddy" && !strings.HasSuffix(clean, ".json") && !strings.HasSuffix(clean, "Caddyfile") {
			return "unsupported"
		}
		return clean
	}
	return ""
}

func dockerNginxRoutes(client *http.Client, containerID, rootConfig string) ([]protocol.IngressRoute, string, string) {
	if rootConfig == "" {
		rootConfig = "/etc/nginx/nginx.conf"
	}
	var routes []protocol.IngressRoute
	visited := map[string]bool{}
	partial := false
	total := 0
	var visit func(string, int) bool
	visit = func(configPath string, depth int) bool {
		if depth > 8 || len(visited) > 64 {
			partial = true
			return false
		}
		configPath = path.Clean(configPath)
		if !strings.HasPrefix(configPath, "/etc/nginx/") {
			partial = true
			return false
		}
		if visited[configPath] {
			return true
		}
		visited[configPath] = true
		data, err := dockerConfigFile(client, containerID, configPath)
		if err != nil {
			partial = true
			return false
		}
		total += len(data)
		if total > 4<<20 {
			partial = true
			return false
		}
		routes = append(routes, parseNginxConfig(containerID, configPath, string(data))...)
		tokens := nginxTokens(string(data))
		if nginxHasServerInclude(tokens) {
			partial = true
		}
		for i := 0; i+2 < len(tokens); i++ {
			if tokens[i] != "include" || tokens[i+2] != ";" {
				continue
			}
			included := tokens[i+1]
			if !path.IsAbs(included) {
				included = path.Join("/etc/nginx", included)
			}
			if strings.ContainsAny(included, "*?[") {
				partial = true
				// The standard image includes this exact file; other wildcard
				// members cannot be enumerated without reading whole archives.
				if included == "/etc/nginx/conf.d/*.conf" {
					visit("/etc/nginx/conf.d/default.conf", depth+1)
				}
				continue
			}
			visit(included, depth+1)
		}
		return true
	}
	if !visit(rootConfig, 0) {
		return nil, "unsupported", "NGINX_CONFIG_UNAVAILABLE"
	}
	if partial {
		return routes, "partial", "NGINX_CONFIG_PARTIAL"
	}
	return routes, "complete", ""
}

func caddyfileComplete(input string) bool {
	depth := 0
	for _, raw := range strings.Split(input, "\n") {
		line := strings.TrimSpace(strings.SplitN(raw, "#", 2)[0])
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "import ") {
			return false
		}
		if line == "}" {
			if depth > 0 {
				depth--
			}
			continue
		}
		if strings.HasSuffix(line, "{") {
			depth++
			continue
		}
		if depth == 0 {
			return false
		}
	}
	return depth == 0
}

func parseCaddyfile(instance, input string) []protocol.IngressRoute {
	var routes []protocol.IngressRoute
	for index, line := range strings.Split(input, "\n") {
		line = strings.TrimSpace(strings.SplitN(line, "#", 2)[0])
		if !strings.HasSuffix(line, "{") {
			continue
		}
		site := strings.TrimSpace(strings.TrimSuffix(line, "{"))
		for _, raw := range strings.Split(site, ",") {
			raw = strings.TrimSpace(raw)
			host := raw
			tls := false
			port := 0
			if strings.HasPrefix(host, "https://") {
				host = strings.TrimPrefix(host, "https://")
				tls = true
				port = 443
			} else if strings.HasPrefix(host, "http://") {
				host = strings.TrimPrefix(host, "http://")
				port = 80
			}
			if i := strings.LastIndexByte(host, ':'); i >= 0 {
				if p, e := strconv.Atoi(host[i+1:]); e == nil {
					port = p
					host = host[:i]
				}
			}
			host = concreteHostname(host)
			if host == "" {
				continue
			}
			route := protocol.IngressRoute{Source: "caddy", Instance: instance, RouteID: "Caddyfile#" + strconv.Itoa(index+1), Hostname: host, Domains: []string{host}, TLSEnabled: tls}
			if port > 0 {
				route.EntryPoint = strconv.Itoa(port)
				route.Listeners = []string{":" + route.EntryPoint}
			}
			route.Key = ingressKey("caddy", instance, route.RouteID, host, route.EntryPoint)
			routes = append(routes, route)
		}
	}
	return routes
}
