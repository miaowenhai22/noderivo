package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/coder/websocket"
)

func TestProxyWebsocketFrames(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	t.Setenv("NODERIVO_CONSOLE_HOST", "console.example.org")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		typ, data, err := c.Read(ctx)
		if err != nil {
			t.Error(err)
			return
		}
		if err = c.Write(ctx, typ, data); err != nil {
			t.Error(err)
		}
	}))
	defer srv.Close()
	t.Setenv("NODERIVO_WEB_CONTROLLER_URL", srv.URL)
	h, err := (options{roles: roles{web: true}}).frontend(fstest.MapFS{"index.html": {Data: []byte("ok")}})
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(h)
	defer proxy.Close()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(proxy.URL, "http")+"/api/stream", &websocket.DialOptions{Host: "console.example.org"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	if err = c.Write(ctx, websocket.MessageBinary, []byte("payload")); err != nil {
		t.Fatal(err)
	}
	typ, data, err := c.Read(ctx)
	if err != nil || typ != websocket.MessageBinary || string(data) != "payload" {
		t.Fatal(err)
	}
}
