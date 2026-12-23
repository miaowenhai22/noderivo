package httpapi

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestEdgePermitLoad(t *testing.T) {
	var sockets, checks atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer c.CloseNow()
		sockets.Add(1)
		if strings.HasSuffix(r.URL.Path, "/v2") {
			servePermitChannel(r.Context(), c, func(ctx context.Context, p *permitWire, id uint64, in edgeRequest, _ <-chan struct{}) {
				checks.Add(1)
				p.send(permitFrame{ID: id, Op: "reply", Reply: &edgeReply{Status: 403}})
			})
			return
		}
		var req edgeRequest
		if wsjson.Read(r.Context(), c, &req) == nil {
			checks.Add(1)
			wsjson.Write(r.Context(), c, edgeReply{Status: 403})
		}
	}))
	defer srv.Close()
	root, stop := context.WithCancel(context.Background())
	defer stop()
	h, err := NewBrowserGateway(root, srv.URL, "https://console.example.test", "r.example.test", srv.URL, "test", http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	for _, load := range []struct{ n, width int }{{100, 1}, {100, 100}, {1000, 20}} {
		before := sockets.Load()
		prev := checks.Load()
		lat := make([]time.Duration, load.n)
		start := time.Now()
		for i := 0; i < load.n; i += load.width {
			var wg sync.WaitGroup
			for j := i; j < i+load.width; j++ {
				wg.Go(func() {
					r := httptest.NewRequest("GET", "/static", nil)
					r.Host = "r-" + strings.Repeat("a", 32) + ".r.example.test"
					r.RemoteAddr = fmt.Sprintf("192.0.2.%d:1234", j%10+1)
					r.Header.Set("Sec-Fetch-Site", "same-origin")
					r.AddCookie(&http.Cookie{Name: accessCookie, Value: "fixture"})
					w := httptest.NewRecorder()
					now := time.Now()
					h.ServeHTTP(w, r)
					lat[j] = time.Since(now)
					if w.Code != 403 {
						t.Errorf("status %d", w.Code)
					}
				})
			}
			wg.Wait()
		}
		sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
		t.Logf("n=%d parallel=%d sockets=%d checks=%d elapsed=%v p50=%v p95=%v", load.n, load.width, sockets.Load()-before, checks.Load()-prev, time.Since(start), lat[load.n/2], lat[load.n*95/100])
		if sockets.Load() != 1 {
			t.Fatalf("got %d channels", sockets.Load())
		}
		if int(checks.Load()-prev) != load.n {
			t.Fatal("lost checks")
		}
	}
	stop()
}

func TestAccessPoolBursts(t *testing.T) {
	base := runtime.NumGoroutine()
	var dials, peak, live atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { time.Sleep(time.Millisecond); io.WriteString(w, "ok") }))
	tr := newAccessHTTPTransport(func(ctx context.Context, _, _ string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
		if err != nil {
			return nil, err
		}
		dials.Add(1)
		n := live.Add(1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		return &trackedPoolConn{Conn: c, live: &live}, nil
	})
	client := http.Client{Transport: tr}
	for range 10 {
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() {
				resp, err := client.Get("http://localhost/")
				if err != nil {
					t.Error(err)
					return
				}
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			})
		}
		wg.Wait()
	}
	tr.CloseIdleConnections()
	srv.Close()
	time.Sleep(50 * time.Millisecond)
	t.Logf("100 requests dials=%d peak=%d live=%d goroutine delta=%d", dials.Load(), peak.Load(), live.Load(), runtime.NumGoroutine()-base)
	if dials.Load() > int32(tr.MaxConnsPerHost) {
		t.Fatal("pool churn between bursts")
	}
	if live.Load() != 0 {
		t.Fatal("leaked connections")
	}
}

type trackedPoolConn struct {
	net.Conn
	live *atomic.Int32
	once sync.Once
}

func (c *trackedPoolConn) Close() error { c.once.Do(func() { c.live.Add(-1) }); return c.Conn.Close() }
