package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func testPermitDial(server *httptest.Server) func(context.Context) (*websocket.Conn, error) {
	return func(ctx context.Context) (*websocket.Conn, error) {
		c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
		return c, err
	}
}

func TestPermitChannelChecksEveryRequest(t *testing.T) {
	var connections, checks atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connections.Add(1)
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		servePermitChannel(r.Context(), c, func(ctx context.Context, wire *permitWire, id uint64, in edgeRequest, _ <-chan struct{}) {
			checks.Add(1)
			wire.send(permitFrame{ID: id, Op: "reply", Reply: &edgeReply{Status: http.StatusUnauthorized}})
		})
	}))
	defer server.Close()
	ctx, stop := context.WithTimeout(context.Background(), 8*time.Second)
	defer stop()
	h := &permitHub{root: ctx}
	dial := testPermitDial(server)
	var group sync.WaitGroup
	for i := 0; i < 100; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			link := h.connect(ctx, dial)
			if link == nil {
				t.Error("failed to establish permit channel")
				return
			}
			req, cancel := context.WithCancel(ctx)
			defer cancel()
			reply, id := link.acquire(req, cancel, edgeRequest{Resource: "unknown"})
			defer link.release(id)
			if reply.Status != http.StatusUnauthorized {
				t.Errorf("unknown resource got %d", reply.Status)
			}
		}()
	}
	group.Wait()
	if n := checks.Load(); n != 100 {
		t.Fatalf("expected 100 independent checks, got %d", n)
	}
	if n := connections.Load(); n != 1 {
		t.Fatalf("100 requests used %d connections, want 1", n)
	}
}

func TestPermitChannelIsolationAndReconnect(t *testing.T) {
	var connections atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		connections.Add(1)
		wire := newPermitWire(r.Context(), c)
		defer wire.close()
		for {
			var f permitFrame
			if !wire.receive(&f) {
				return
			}
			switch f.Op {
			case "ping":
				wire.send(permitFrame{Op: "pong"})
			case "open":
				out := &edgeReply{Status: 200, Request: fmt.Sprint(f.ID), Session: f.Input.Resource}
				wire.send(permitFrame{ID: f.ID, Op: "reply", Reply: out})
			case "touch":
				wire.send(permitFrame{ID: f.ID, Op: "revoke"})
			}
		}
	}))
	defer server.Close()
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	h := &permitHub{root: ctx}
	dial := testPermitDial(server)
	link := h.connect(ctx, dial)
	if link == nil {
		t.Fatal("no link")
	}
	first, cancelFirst := context.WithCancel(ctx)
	defer cancelFirst()
	second, cancelSecond := context.WithCancel(ctx)
	defer cancelSecond()
	a, id := link.acquire(first, cancelFirst, edgeRequest{Resource: "one"})
	defer link.release(id)
	b, other := link.acquire(second, cancelSecond, edgeRequest{Resource: "two"})
	defer link.release(other)
	if a.Session != "one" || b.Session != "two" || a.Request == b.Request {
		t.Fatal("lost per-request identity")
	}
	link.send(permitFrame{ID: id, Op: "touch"})
	select {
	case <-first.Done():
	case <-ctx.Done():
		t.Fatal("revoke did not reach request")
	}
	if second.Err() != nil {
		t.Fatal("revoke cancelled unrelated request")
	}
	link.socket.CloseNow()
	select {
	case <-second.Done():
	case <-ctx.Done():
		t.Fatal("link loss did not cancel live request")
	}
	if next := h.connect(ctx, dial); next == nil || next == link || next.ctx.Err() != nil {
		t.Fatal("expected one fresh channel after disconnect")
	} else {
		final, cancel := context.WithCancel(ctx)
		defer cancel()
		got, id := next.acquire(final, cancel, edgeRequest{Resource: "three"})
		defer next.release(id)
		if got.Session != "three" || connections.Load() != 2 {
			t.Fatal("fresh connection failed")
		}
	}
}

func TestPermitMixedIsolation(t *testing.T) {
	var calls atomic.Int32
	ended := make(chan struct{}, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		servePermitChannel(r.Context(), c, func(ctx context.Context, wire *permitWire, id uint64, in edgeRequest, _ <-chan struct{}) {
			calls.Add(1)
			if in.Cookie == "wait" {
				<-ctx.Done()
				ended <- struct{}{}
				return
			}
			status := 200
			if in.Cookie == "denied" {
				status = 403
			}
			wire.send(permitFrame{ID: id, Op: "reply", Reply: &edgeReply{Status: status, Session: in.Cookie, Target: in.Resource}})
		})
	}))
	defer srv.Close()
	root, stop := context.WithTimeout(context.Background(), 15*time.Second)
	defer stop()
	hub := permitHub{root: root}
	link := hub.connect(root, testPermitDial(srv))
	if link == nil {
		t.Fatal("dial failed")
	}
	for _, timeout := range []bool{false, true} {
		ctx, cancel := context.WithTimeout(root, 100*time.Millisecond)
		if !timeout {
			timer := time.AfterFunc(30*time.Millisecond, cancel)
			defer timer.Stop()
		}
		got, id := link.acquire(ctx, cancel, edgeRequest{Cookie: "wait"})
		cancel()
		link.release(id)
		if got.Status != 503 {
			t.Fatal("cancelled request was authorized")
		}
		select {
		case <-ended:
		case <-time.After(time.Second):
			t.Fatal("controller did not release request")
		}
	}
	for range 10 {
		var group sync.WaitGroup
		for i := range 100 {
			group.Go(func() {
				ctx, cancel := context.WithCancel(root)
				defer cancel()
				in := edgeRequest{Resource: fmt.Sprint("resource-", i%7), Cookie: fmt.Sprint("user-", i%11)}
				status := 200
				if i%5 == 0 {
					in.Cookie = "denied"
					status = 403
				}
				reply, id := link.acquire(ctx, cancel, in)
				defer link.release(id)
				if reply.Status != status || reply.Session != in.Cookie || reply.Target != in.Resource {
					t.Error("response crossed stream boundary")
				}
			})
		}
		group.Wait()
	}
	link.mu.Lock()
	defer link.mu.Unlock()
	if len(link.waiting) != 0 || calls.Load() != 1002 {
		t.Fatal("pending or replayed authorization")
	}
}

func TestPermitCancelledDialWaiter(t *testing.T) {
	root, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	h := permitHub{root: root}
	started, unblock := make(chan struct{}), make(chan struct{})
	var attempts atomic.Int32
	dial := func(ctx context.Context) (*websocket.Conn, error) {
		if attempts.Add(1) == 1 {
			close(started)
		}
		select {
		case <-unblock:
		case <-ctx.Done():
		}
		return nil, context.DeadlineExceeded
	}
	finished := make(chan *permitLink, 1)
	go func() { finished <- h.connect(root, dial) }()
	<-started
	ctx, cancel := context.WithTimeout(root, 30*time.Millisecond)
	defer cancel()
	if h.connect(ctx, dial) != nil || root.Err() != nil {
		t.Fatal("request could not leave shared dial independently")
	}
	close(unblock)
	if <-finished != nil || h.connect(root, dial) != nil || attempts.Load() != 1 {
		t.Fatal("failed dial retried without backoff")
	}
}

func TestPermitLimitReasons(t *testing.T) {
	for _, tc := range []struct {
		err    error
		reason string
	}{
		{errAccessLimit, "session_queue_full"},
		{errAccessWaitTimeout, "session_wait_timeout"},
	} {
		if permitStatus(tc.err) != 429 || permitLimitReason(tc.err) != tc.reason {
			t.Errorf("reason %q not preserved", tc.reason)
		}
	}
	if permitLimitReason(errAccessOffline) != "" || permitStatus(errAccessOffline) != 503 {
		t.Fatal("offline mislabeled as a limit")
	}
}

func TestPermitReconnectDiscardsIdleControllerPOST(t *testing.T) {
	peers := make(chan string, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			peers <- r.RemoteAddr
			writeJSON(w, 200, edgeReply{Status: 200})
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		<-conn.CloseRead(r.Context()).Done()
	}))
	defer server.Close()
	edge := browserEdge{controller: server.URL, client: server.Client()}
	post := func() string {
		t.Helper()
		if _, status := edge.post(t.Context(), "dial", edgeRequest{}); status != 200 {
			t.Fatalf("dial returned %d", status)
		}
		return <-peers
	}
	first := post()
	if post() != first {
		t.Fatal("healthy Controller POST connection was not reused")
	}
	conn, err := edge.dialPermitChannel(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if post() == first {
		t.Fatal("new permit channel retained the previous idle POST connection")
	}
}
