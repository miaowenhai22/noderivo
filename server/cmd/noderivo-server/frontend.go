package main

import (
	"errors"
	"io/fs"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
)

func consoleHost() string {
	u, err := url.Parse(os.Getenv("NODERIVO_CONSOLE_ORIGIN"))
	if err != nil {
		return ""
	}
	return strings.ToLower(setting("CONSOLE_HOST", u.Hostname()))
}

func upstream(local bool, addr string) (http.Handler, error) {
	target := os.Getenv("NODERIVO_WEB_CONTROLLER_URL")
	if local {
		host, err := localAddress(addr)
		if err != nil {
			return nil, err
		}
		target = "http://" + host
	}
	u, err := url.Parse(target)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, errors.New("invalid internal upstream URL")
	}
	return &httputil.ReverseProxy{Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(u)
		p.Out.Host = p.In.Host
		p.Out.Header.Del("X-Real-IP")
		p.SetXForwarded()
	}, Transport: &http.Transport{}}, nil
}

var label = regexp.MustCompile("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")

func domain(s string) bool {
	if len(s) > 253 || !strings.Contains(s, ".") {
		return false
	}
	for _, part := range strings.Split(s, ".") {
		if !label.MatchString(part) {
			return false
		}
	}
	return true
}

func (o options) frontend(ui fs.FS) (http.Handler, error) {
	if _, err := fs.Stat(ui, "index.html"); err != nil {
		return nil, errors.New("web role requires built UI assets")
	}
	console := consoleHost()
	if !domain(console) {
		return nil, errors.New("invalid Console host")
	}
	api, err := upstream(o.controller, o.ctrlAddr)
	if err != nil {
		return nil, err
	}
	gw := strings.ToLower(os.Getenv("NODERIVO_GATEWAY_HOST"))
	zone := strings.ToLower(os.Getenv("NODERIVO_ACCESS_ZONE"))
	var edge http.Handler
	if o.gateway {
		if !domain(gw) || !domain(zone) || gw == console || console == zone || gw == zone || strings.HasSuffix(console, "."+zone) || strings.HasSuffix(gw, "."+zone) {
			return nil, errors.New("invalid or overlapping Console, Gateway and access hosts")
		}
		edge, err = upstream(true, o.gwAddr)
		if err != nil {
			return nil, err
		}
	}
	files := http.FileServerFS(ui)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(r.Host)
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		if host != console {
			sub, ok := strings.CutSuffix(host, "."+zone)
			if edge != nil && (host == gw || (ok && label.MatchString(sub))) {
				edge.ServeHTTP(w, r)
				return
			}
			http.NotFound(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/healthz" {
			http.MaxBytesHandler(api, 4<<20).ServeHTTP(w, r)
			return
		}
		if r.Method != "GET" && r.Method != "HEAD" {
			w.WriteHeader(405)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" {
			name = "index.html"
		}
		if !fs.ValidPath(name) || name == "README.txt" {
			http.NotFound(w, r)
			return
		}
		info, err := fs.Stat(ui, name)
		if err != nil || info.IsDir() {
			if strings.HasPrefix(name, "downloads/") || strings.HasPrefix(name, "assets/") || path.Ext(name) != "" {
				http.NotFound(w, r)
				return
			}
			r = r.Clone(r.Context())
			r.URL.Path = "/"
			r.URL.RawPath = ""
		}
		if name == "cli-release.json" || name == "index.html" || r.URL.Path == "/" {
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	}), nil
}
