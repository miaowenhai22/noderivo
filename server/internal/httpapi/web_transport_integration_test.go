package httpapi

// Real Agent/Relay regression for the internal web transport. No browser API.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
	"github.com/miaonex/noderivo/server/internal/domain"
	serverTunnel "github.com/miaonex/noderivo/server/internal/tunnel"
)

type spikeDialer struct {
	manager  *serverTunnel.Manager
	endpoint protocol.ServiceEndpoint
	mu       sync.Mutex
	sessions []string
}

// The formal facade joins the in-process client to the unchanged Agent Relay.
func (d *spikeDialer) serverTunnelDial(ctx context.Context, readIdleTimeout time.Duration) (net.Conn, error) {
	result, err := d.manager.DialClient(ctx, serverTunnel.WebDialInput{
		NodeID: "node-1", ServiceID: "service-1", ResourceID: "resource-1", AuditID: "audit-1", UserID: "spike-user",
		RelayURL: "/api/tunnels/relay", Endpoint: d.endpoint, AuthenticatedAt: time.Now(), ReadIdleTimeout: readIdleTimeout,
	})
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.sessions = append(d.sessions, result.TunnelSessionID)
	d.mu.Unlock()
	return result.Conn, nil
}

func (d *spikeDialer) client(timeout time.Duration) *http.Client {
	transport := &http.Transport{
		Proxy: nil, ForceAttemptHTTP2: false, DisableKeepAlives: true,
		MaxConnsPerHost: 100, ResponseHeaderTimeout: timeout,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.serverTunnelDial(ctx, 0)
		},
	}
	return &http.Client{Transport: transport, Timeout: timeout}
}

func (d *spikeDialer) snapshot() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.sessions)
}

func (d *spikeDialer) waitClean(t *testing.T, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		active := 0
		for _, id := range d.snapshot() {
			status, err := d.manager.Get(id, "")
			if err == nil && status.Status != "FAILED" && status.Status != "CLOSED" && status.Status != "EXPIRED" {
				active++
			}
		}
		if active == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d tunnel sessions remained active", active)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func startSpikeAgent(t *testing.T, baseURL, token string) func() {
	t.Helper()
	repoRoot, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "http-transport-test-agent")
	build := exec.Command("go", "build", "-o", binary, "./agent/testdata/http-transport-agent")
	build.Dir = repoRoot
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build Agent helper: %v\n%s", err, output)
	}
	cmd := exec.Command(binary, baseURL, token)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = cmd.Process.Signal(os.Interrupt)
			done := make(chan struct{})
			go func() { _ = cmd.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
		})
	}
}

func TestWebTransportRealAgent(t *testing.T) {
	streamRelease := make(chan struct{})
	streamStarted := make(chan struct{}, 1)
	cancelStarted := make(chan struct{}, 1)
	earlyStarted := make(chan struct{}, 1)
	earlyCancelled := make(chan struct{}, 1)
	var targetConnections atomic.Int64
	target := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/get":
			w.Header().Set("X-Spike", "get")
			_, _ = io.WriteString(w, "hello over relay")
		case "/post":
			body, _ := io.ReadAll(r.Body)
			_, _ = w.Write(body)
		case "/chunked":
			for i := 0; i < 3; i++ {
				_, _ = fmt.Fprintf(w, "chunk-%d\n", i)
				w.(http.Flusher).Flush()
				time.Sleep(5 * time.Millisecond)
			}
		case "/stream":
			_, _ = io.WriteString(w, "first\n")
			w.(http.Flusher).Flush()
			streamStarted <- struct{}{}
			select {
			case <-streamRelease:
				_, _ = io.WriteString(w, "second\n")
			case <-r.Context().Done():
			}
		case "/cancel":
			cancelStarted <- struct{}{}
			<-r.Context().Done()
		case "/early":
			_, _ = io.WriteString(w, "first\n")
			w.(http.Flusher).Flush()
			earlyStarted <- struct{}{}
			<-r.Context().Done()
			earlyCancelled <- struct{}{}
		case "/next-event":
			select {
			case <-time.After(25 * time.Second):
				_, _ = io.WriteString(w, "ready")
			case <-r.Context().Done():
			}
		case "/no-headers":
			<-r.Context().Done()
		case "/slow":
			select {
			case <-time.After(500 * time.Millisecond):
				_, _ = io.WriteString(w, "late")
			case <-r.Context().Done():
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	target.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			targetConnections.Add(1)
		case http.StateClosed:
			targetConnections.Add(-1)
		}
	}
	target.Start()
	defer target.Close()
	_, portText, err := net.SplitHostPort(strings.TrimPrefix(target.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portText)
	fake := newMemoryStore()
	agentToken := "http-spike-agent-token-with-enough-entropy"
	fake.tokenHash = digest(agentToken)
	fake.nodes["node-1"] = domain.Node{ID: "node-1", Name: "spike-node"}
	api := newMemoryAPI(fake, slog.New(slog.NewTextHandler(io.Discard, nil)), "admin", "unused", time.Hour, false)
	api.tunnels = serverTunnel.NewManager(2*time.Second, serverTunnel.Hooks{WebConnected: func(_, _ string) error { return nil }})
	controller := httptest.NewServer(api.Handler())
	defer controller.Close()
	stopAgent := startSpikeAgent(t, controller.URL, agentToken)
	defer stopAgent()
	deadline := time.Now().Add(5 * time.Second)
	for !api.tunnels.AgentOnline("node-1") {
		if time.Now().After(deadline) {
			t.Fatal("Agent did not connect")
		}
		time.Sleep(10 * time.Millisecond)
	}
	dialer := &spikeDialer{manager: api.tunnels, endpoint: protocol.ServiceEndpoint{Type: "tcp", Host: "127.0.0.1", Port: port}}
	client := dialer.client(5 * time.Second)
	defer client.CloseIdleConnections()
	requestURL := "http://approved-service.invalid"

	t.Run("GET", func(t *testing.T) {
		response, err := client.Get(requestURL + "/get")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		if response.StatusCode != 200 || response.Header.Get("X-Spike") != "get" || string(body) != "hello over relay" {
			t.Fatalf("status=%d body=%q", response.StatusCode, body)
		}
	})
	t.Run("keep_alive_reuses_relay", func(t *testing.T) {
		before := len(dialer.snapshot())
		transport := newAccessHTTPTransport(func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.serverTunnelDial(ctx, accessHTTPRelayReadIdleTimeout)
		})
		defer transport.CloseIdleConnections()
		shared := &http.Client{Transport: transport}
		for i := 0; i < 20; i++ {
			response, err := shared.Get(requestURL + "/get")
			if err != nil {
				t.Fatalf("request %d: %v", i, err)
			}
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil || response.StatusCode != http.StatusOK || string(body) != "hello over relay" {
				t.Fatalf("request %d: status=%d body=%q err=%v", i, response.StatusCode, body, err)
			}
		}
		if got := len(dialer.snapshot()) - before; got != 1 {
			t.Fatalf("20 HTTP requests created %d Tunnel Sessions", got)
		}
	})
	t.Run("ordinary_HTTP_response_header_budget", func(t *testing.T) {
		transport := newAccessHTTPTransport(func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.serverTunnelDial(ctx, accessHTTPRelayReadIdleTimeout)
		})
		defer transport.CloseIdleConnections()
		if transport.ResponseHeaderTimeout != 40*time.Second {
			t.Fatalf("response header timeout = %v", transport.ResponseHeaderTimeout)
		}
		client := &http.Client{Transport: transport}
		ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
		defer cancel()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL+"/next-event", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || response.StatusCode != http.StatusOK || string(body) != "ready" {
			t.Fatalf("delayed response: status=%d body=%q err=%v", response.StatusCode, body, err)
		}
		noHeaders, cancelNoHeaders := context.WithTimeout(context.Background(), 55*time.Second)
		defer cancelNoHeaders()
		request, err = http.NewRequestWithContext(noHeaders, http.MethodGet, requestURL+"/no-headers", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err = client.Do(request)
		if err == nil {
			_ = response.Body.Close()
			t.Fatal("upstream without headers unexpectedly responded")
		}
		if noHeaders.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected a transport response header timeout, got %v", err)
		}
	})
	t.Run("POST", func(t *testing.T) {
		payload := bytes.Repeat([]byte("spike-post-"), 10000)
		response, err := client.Post(requestURL+"/post", "application/octet-stream", bytes.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		if !bytes.Equal(body, payload) {
			t.Fatalf("POST body mismatch: %d bytes", len(body))
		}
	})
	t.Run("chunked", func(t *testing.T) {
		response, err := client.Get(requestURL + "/chunked")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		if !slices.Contains(response.TransferEncoding, "chunked") || string(body) != "chunk-0\nchunk-1\nchunk-2\n" {
			t.Fatalf("transfer=%v body=%q", response.TransferEncoding, body)
		}
	})
	t.Run("streaming", func(t *testing.T) {
		response, err := client.Get(requestURL + "/stream")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		select {
		case <-streamStarted:
		case <-time.After(time.Second):
			t.Fatal("target did not start stream")
		}
		first := make([]byte, 6)
		if _, err := io.ReadFull(response.Body, first); err != nil || string(first) != "first\n" {
			t.Fatalf("first=%q err=%v", first, err)
		}
		close(streamRelease)
		second, err := io.ReadAll(response.Body)
		if err != nil || string(second) != "second\n" {
			t.Fatalf("second=%q err=%v", second, err)
		}
	})
	t.Run("cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		request, _ := http.NewRequestWithContext(ctx, http.MethodGet, requestURL+"/cancel", nil)
		result := make(chan error, 1)
		go func() {
			response, err := client.Do(request)
			if response != nil {
				_ = response.Body.Close()
			}
			result <- err
		}()
		select {
		case <-cancelStarted:
		case <-time.After(time.Second):
			t.Fatal("target did not receive request")
		}
		cancel()
		select {
		case err := <-result:
			if err == nil {
				t.Fatal("cancelled request succeeded")
			}
		case <-time.After(time.Second):
			t.Fatal("cancelled request did not return")
		}
	})
	t.Run("early_close", func(t *testing.T) {
		response, err := client.Get(requestURL + "/early")
		if err != nil {
			t.Fatal(err)
		}
		select {
		case <-earlyStarted:
		case <-time.After(time.Second):
			t.Fatal("target did not start")
		}
		first := make([]byte, 6)
		if _, err := io.ReadFull(response.Body, first); err != nil || string(first) != "first\n" {
			t.Fatalf("first=%q err=%v", first, err)
		}
		_ = response.Body.Close()
		select {
		case <-earlyCancelled:
		case <-time.After(time.Second):
			t.Fatal("target connection not cancelled after early close")
		}
	})
	t.Run("header_timeout", func(t *testing.T) {
		shortClient := dialer.client(80 * time.Millisecond)
		defer shortClient.CloseIdleConnections()
		if response, err := shortClient.Get(requestURL + "/slow"); err == nil {
			response.Body.Close()
			t.Fatal("slow request unexpectedly succeeded")
		}
	})
	t.Run("connection_refused", func(t *testing.T) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		closedPort := listener.Addr().(*net.TCPAddr).Port
		_ = listener.Close()
		refused := &spikeDialer{manager: api.tunnels, endpoint: protocol.ServiceEndpoint{Type: "tcp", Host: "127.0.0.1", Port: closedPort}}
		refusedClient := refused.client(time.Second)
		defer refusedClient.CloseIdleConnections()
		if response, err := refusedClient.Get(requestURL + "/get"); err == nil {
			response.Body.Close()
			t.Fatal("refused target unexpectedly succeeded")
		}
		refused.waitClean(t, time.Second)
	})
	t.Run("concurrency", func(t *testing.T) {
		for _, count := range []int{1, 8} {
			dialer.waitClean(t, 3*time.Second)
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			baseG := runtime.NumGoroutine()
			var peakG int
			var peakHeap uint64
			peakG = baseG
			peakHeap = before.HeapAlloc
			stopMonitor := make(chan struct{})
			monitorDone := make(chan struct{})
			go func() {
				defer close(monitorDone)
				ticker := time.NewTicker(time.Millisecond)
				defer ticker.Stop()
				for {
					select {
					case <-stopMonitor:
						return
					case <-ticker.C:
						if n := runtime.NumGoroutine(); n > peakG {
							peakG = n
						}
						var sample runtime.MemStats
						runtime.ReadMemStats(&sample)
						if sample.HeapAlloc > peakHeap {
							peakHeap = sample.HeapAlloc
						}
					}
				}
			}()
			start := make(chan struct{})
			latencies := make(chan time.Duration, count)
			errorsCh := make(chan error, count)
			var wg sync.WaitGroup
			beforeSessions := len(dialer.snapshot())
			startedWall := time.Now()
			for i := 0; i < count; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					started := time.Now()
					response, err := client.Get(requestURL + "/get")
					if err != nil {
						errorsCh <- err
						return
					}
					body, err := io.ReadAll(response.Body)
					_ = response.Body.Close()
					if err != nil || string(body) != "hello over relay" {
						errorsCh <- fmt.Errorf("body=%q err=%v", body, err)
						return
					}
					latencies <- time.Since(started)
				}()
			}
			close(start)
			wg.Wait()
			wall := time.Since(startedWall)
			close(stopMonitor)
			<-monitorDone
			close(errorsCh)
			for err := range errorsCh {
				t.Error(err)
			}
			if t.Failed() {
				return
			}
			values := make([]time.Duration, 0, count)
			for len(latencies) > 0 {
				values = append(values, <-latencies)
			}
			if len(values) != count {
				t.Fatalf("completed %d/%d", len(values), count)
			}
			sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
			dialer.waitClean(t, 3*time.Second)
			closeDeadline := time.Now().Add(time.Second)
			for targetConnections.Load() != 0 && time.Now().Before(closeDeadline) {
				time.Sleep(time.Millisecond)
			}
			if targetConnections.Load() != 0 {
				t.Fatalf("target sockets still open: %d", targetConnections.Load())
			}
			time.Sleep(10 * time.Millisecond)
			settledG := runtime.NumGoroutine()
			runtime.ReadMemStats(&after)
			if after.HeapAlloc > peakHeap {
				peakHeap = after.HeapAlloc
			}
			t.Logf("concurrency=%d sessions=%d p50_ms=%.2f p95_ms=%.2f wall_ms=%.2f peak_goroutines=%d baseline_goroutines=%d settled_goroutines=%d total_alloc_kib=%.1f peak_heap_kib=%.1f heap_after_kib=%.1f target_sockets=%d",
				count, len(dialer.snapshot())-beforeSessions, float64(values[(count-1)/2].Microseconds())/1000,
				float64(values[int(float64(count-1)*0.95)].Microseconds())/1000, float64(wall.Microseconds())/1000,
				peakG, baseG, settledG, float64(after.TotalAlloc-before.TotalAlloc)/1024, float64(peakHeap)/1024, float64(after.HeapAlloc)/1024, targetConnections.Load())
		}
	})
	dialer.waitClean(t, 3*time.Second)
	stopAgent()
	deadline = time.Now().Add(2 * time.Second)
	for api.tunnels.AgentOnline("node-1") {
		if time.Now().After(deadline) {
			t.Fatal("Agent remained registered after stop")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := dialer.serverTunnelDial(context.Background(), 0); !errors.Is(err, serverTunnel.ErrAgentOffline) {
		t.Fatalf("offline Agent result: %v", err)
	}
}
