package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"testing/fstest"
	"time"
)

func TestOptions(t *testing.T) {
	t.Setenv("NODERIVO_ROLES", "")
	os.Unsetenv("NODERIVO_ROLES")
	o, e := optionsFor(nil)
	if e != nil || o.roles != (roles{controller: true}) {
		t.Fatal(o, e)
	}
	t.Setenv("NODERIVO_ROLES", "gateway")
	o, e = optionsFor([]string{"--roles=web,controller", "--healthcheck"})
	if e != nil || !o.check || !o.web || !o.controller || o.gateway {
		t.Fatal(o, e)
	}
	if _, e = optionsFor([]string{"--roles="}); e == nil {
		t.Fatal("empty roles accepted")
	}
}

func front(t *testing.T) http.Handler {
	t.Helper()
	t.Setenv("NODERIVO_CONSOLE_HOST", "console.example.org")
	t.Setenv("NODERIVO_GATEWAY_HOST", "gw.example.org")
	t.Setenv("NODERIVO_ACCESS_ZONE", "r.example.org")
	backend := func(role string) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Upgrade") == "websocket" {
				conn, b, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(3 * time.Second))
				fmt.Fprint(b, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
				b.Flush()
				io.CopyN(conn, b, 4)
				return
			}
			if r.URL.Path == "/healthz" {
				w.WriteHeader(200)
				return
			}
			fmt.Fprint(w, role, " ", r.Host, " ", r.URL.RequestURI(), " ", r.Header.Get("Origin"))
		}))
		t.Cleanup(srv.Close)
		return srv.Listener.Addr().String()
	}
	o := options{roles: roles{true, true, true}, gwAddr: backend("gateway"), ctrlAddr: backend("api")}
	ui := fstest.MapFS{"index.html": {Data: []byte("console")}, "downloads/app": {Data: []byte("binary")}}
	h, e := o.frontend(ui)
	if e != nil {
		t.Fatal(e)
	}
	t.Setenv("NODERIVO_WEB_CONTROLLER_URL", "http://"+o.ctrlAddr)
	if _, e = (options{roles: roles{web: true}}).frontend(ui); e != nil {
		t.Fatal(e)
	}
	t.Setenv("NODERIVO_GATEWAY_HOST", "console.example.org")
	if _, e = o.frontend(ui); e == nil {
		t.Fatal("host collision")
	}
	return h
}
func TestHostRoutes(t *testing.T) {
	h := front(t)
	for _, c := range []struct {
		host, path string
		status     int
		body       string
	}{
		{"console", "/", 200, "console"}, {"console", "/settings", 200, "console"},
		{"console", "/downloads/app", 200, "binary"}, {"console", "/downloads/absent", 404, ""},
		{"console", "/api/x?q=1", 200, "api console.example.org /api/x?q=1 https://console.example.org"},
		{"gw", "/relay", 200, "gateway gw.example.org /relay https://gw.example.org"},
		{"demo.r", "/grafana", 200, "gateway demo.r.example.org /grafana https://demo.r.example.org"},
		{"a.b.r", "/", 404, ""}, {"evil", "/", 404, ""}, {"r", "/", 404, ""},
	} {
		req := httptest.NewRequest("GET", c.path, nil)
		req.Host = c.host + ".example.org"
		req.Header.Set("Origin", "https://"+req.Host)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != c.status || (c.body != "" && w.Body.String() != c.body) {
			t.Errorf("%v: %d %q", c, w.Code, w.Body.String())
		}
	}
}
func TestUpgrade(t *testing.T) {
	s := httptest.NewServer(front(t))
	defer s.Close()
	for _, host := range []string{"console", "gw", "demo.r"} {
		conn, e := net.DialTimeout("tcp", s.Listener.Addr().String(), time.Second)
		if e != nil {
			t.Fatal(e)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(3 * time.Second))
		fmt.Fprintf(conn, "GET /api/stream HTTP/1.1\r\nHost: %s.example.org\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n", host)
		b := bufio.NewReader(conn)
		resp, e := http.ReadResponse(b, nil)
		if e != nil || resp.StatusCode != 101 {
			t.Fatal(resp, e)
		}
		io.WriteString(conn, "ping")
		data := make([]byte, 4)
		if _, e = io.ReadFull(b, data); e != nil || string(data) != "ping" {
			t.Fatal(e)
		}
		conn.Close()
	}
}

func TestBindRollbackAndShutdown(t *testing.T) {
	reserve := func() net.Listener {
		l, e := net.Listen("tcp", "127.0.0.1:0")
		if e != nil {
			t.Fatal(e)
		}
		return l
	}
	used := reserve()
	defer used.Close()
	first := reserve()
	addr := first.Addr().String()
	first.Close()
	if _, e := bindAll([]string{addr, used.Addr().String()}); e == nil {
		t.Fatal("bind conflict")
	}
	ls, e := bindAll([]string{addr})
	if e != nil {
		t.Fatal(e)
	}
	defer closeAll(ls)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- serveAll(ctx, []*http.Server{newHTTP(addr, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))}, ls)
	}()
	o := options{roles: roles{gateway: true}, gwAddr: addr}
	if e = o.health(); e != nil {
		t.Fatal(e)
	}
	cancel()
	select {
	case e = <-done:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown timeout")
	}
	if o.health() == nil {
		t.Fatal("still healthy")
	}
}
