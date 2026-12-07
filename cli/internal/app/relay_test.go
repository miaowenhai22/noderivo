package app

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestRelayTransportCreatesSessionPerLocalConnection(t *testing.T) {
	var created atomic.Int32
	sessions := make(chan TunnelSession, 2)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/tunnel-sessions", func(w http.ResponseWriter, r *http.Request) {
		created.Add(1)
		var input struct {
			ServiceID string `json:"service_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.ServiceID != "ssh-service" {
			t.Errorf("session input = %#v, %v", input, err)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"session_id": "ts_test", "relay_url": "/api/tunnels/relay", "ticket": "ticket-with-at-least-thirty-two-characters", "expires_in": 60})
	})
	mux.HandleFunc("GET /api/tunnel-sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"session_id": r.PathValue("id"), "status": "CONNECTED"})
	})
	mux.HandleFunc("GET /api/tunnels/relay", func(w http.ResponseWriter, r *http.Request) {
		connection, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		stream := websocket.NetConn(r.Context(), connection, websocket.MessageBinary)
		_, _ = io.Copy(stream, stream)
		_ = stream.Close()
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	client := NewClient(Config{Server: server.URL, Token: "cli-token"})
	var plan ConnectPlan
	plan.Transport.Type = "relay"
	plan.Node.Name = "node"
	plan.Service.ID = "ssh-service"
	plan.Service.Name = "SSH"
	plan.Service.Type = "ssh"
	tunnel, err := (RelayTransport{Client: client, Version: "test", Err: io.Discard, OnSession: func(session TunnelSession, localPort int) {
		if localPort == 0 {
			t.Error("session callback received zero local port")
		}
		sessions <- session
	}}).Start(context.Background(), plan, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer tunnel.Stop()
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(tunnel.LocalPort()))
	for _, payload := range []string{"first", "second"} {
		connection, err := net.DialTimeout("tcp", address, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := connection.Write([]byte(payload)); err != nil {
			t.Fatal(err)
		}
		response := make([]byte, len(payload))
		if _, err := io.ReadFull(connection, response); err != nil {
			t.Fatal(err)
		}
		if string(response) != payload {
			t.Fatalf("echo = %q", response)
		}
		connection.Close()
	}
	if created.Load() != 2 {
		t.Fatalf("created sessions = %d", created.Load())
	}
	for range 2 {
		if session := <-sessions; session.SessionID != "ts_test" {
			t.Fatalf("session = %#v", session)
		}
	}
}

func TestRelayListenerUsesAllocatedLoopbackPortAndStopsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var plan ConnectPlan
	plan.Transport.Type = "relay"
	tunnelInterface, err := (RelayTransport{Client: &Client{}}).Start(ctx, plan, 0)
	if err != nil {
		t.Fatal(err)
	}
	tunnel := tunnelInterface.(*relayTunnel)
	address, ok := tunnel.listener.Addr().(*net.TCPAddr)
	if !ok || !address.IP.IsLoopback() || address.Port == 0 || tunnel.LocalPort() != address.Port {
		t.Fatalf("listener address = %#v, local port = %d", tunnel.listener.Addr(), tunnel.LocalPort())
	}
	cancel()
	select {
	case err := <-tunnel.Done():
		if err != nil {
			t.Fatalf("cancel result = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("listener did not stop after context cancellation")
	}
	if _, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(address.Port)), 100*time.Millisecond); err == nil {
		t.Fatal("listener still accepts connections after cancellation")
	}
}
