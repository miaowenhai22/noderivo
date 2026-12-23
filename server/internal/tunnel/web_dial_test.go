package tunnel

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
)

func webInput(user, resource string) CreateInput {
	return CreateInput{NodeID: "node", ServiceID: "service", ResourceID: resource, UserID: user,
		AuditID: "audit", RelayURL: "/relay", AuthenticatedAt: time.Now(),
		Endpoint: protocol.ServiceEndpoint{Type: "tcp", Host: "127.0.0.1", Port: 8080}}
}

func TestWebTransportLimitsAndRevocation(t *testing.T) {
	m := NewManager(time.Minute, Hooks{})
	unregister := m.RegisterAgent("node", func(protocol.ControlMessage) error { return nil }, func() {})
	defer unregister()
	var owned []string
	for i := 0; i < webUserActiveLimit; i++ {
		created, err := m.Create(webInput("user", fmt.Sprintf("resource-%d", i/8)))
		if err != nil {
			t.Fatal(err)
		}
		owned = append(owned, created.SessionID)
	}
	if _, err := m.Create(webInput("user", "fifth-origin")); !errors.Is(err, ErrWebLimit) {
		t.Fatalf("per-user limit: %v", err)
	}
	m.Close(owned[0], "client_closed")
	if _, err := m.Create(webInput("user", "fifth-origin")); err != nil {
		t.Fatalf("capacity not released: %v", err)
	}
	for i := 0; i < 8; i++ {
		if _, err := m.Create(webInput(fmt.Sprintf("resource-user-%d", i), "shared")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.Create(webInput("extra", "shared")); !errors.Is(err, ErrWebLimit) {
		t.Fatalf("per-Resource limit: %v", err)
	}
	m.CloseResource("shared")
	if m.webResources["shared"] != 0 {
		t.Fatal("Resource revocation retained capacity")
	}
	if _, err := m.Create(webInput("extra", "shared")); err != nil {
		t.Fatalf("Resource capacity not released: %v", err)
	}
	m.CloseUser("user", "account_disabled")
	if m.webUsers["user"] != 0 {
		t.Fatal("User revocation retained capacity")
	}
	stale := webInput("user", "fresh")
	stale.AuthenticatedAt = time.Now().Add(-time.Second)
	if _, err := m.Create(stale); !errors.Is(err, ErrUserRevoked) {
		t.Fatalf("old authentication survived revocation: %v", err)
	}
	global := NewManager(time.Minute, Hooks{})
	globalUnregister := global.RegisterAgent("node", func(protocol.ControlMessage) error { return nil }, func() {})
	defer globalUnregister()
	for i := 0; i < 64; i++ {
		if _, err := global.Create(webInput(fmt.Sprintf("global-user-%d", i), fmt.Sprintf("global-resource-%d", i))); err != nil {
			t.Fatalf("global fill %d: %v", i, err)
		}
	}
	if _, err := global.Create(webInput("one-more", "one-more")); !errors.Is(err, ErrWebLimit) {
		t.Fatalf("global limit: %v", err)
	}
	rate := NewManager(time.Minute, Hooks{})
	rateUnregister := rate.RegisterAgent("node", func(protocol.ControlMessage) error { return nil }, func() {})
	defer rateUnregister()
	// Production Grafana login produced 148 attempts in one rolling minute.
	// Short, fully closed Sessions must leave room for that page load.
	for i := 0; i < webUserStartsPerMinute; i++ {
		created, err := rate.Create(webInput("rate-user", fmt.Sprintf("rate-resource-%d", i)))
		if err != nil {
			t.Fatalf("rate fill %d: %v", i, err)
		}
		rate.Close(created.SessionID, "client_closed")
	}
	if _, err := rate.Create(webInput("rate-user", "rate-extra")); !errors.Is(err, ErrWebRateLimit) {
		t.Fatalf("per-user rate limit: %v", err)
	}
	globalRate := NewManager(time.Minute, Hooks{})
	globalRateUnregister := globalRate.RegisterAgent("node", func(protocol.ControlMessage) error { return nil }, func() {})
	defer globalRateUnregister()
	for i := 0; i < webGlobalStartsPerMinute; i++ {
		created, err := globalRate.Create(webInput(fmt.Sprintf("rate-user-%d", i), fmt.Sprintf("rate-resource-%d", i)))
		if err != nil {
			t.Fatalf("global rate fill %d: %v", i, err)
		}
		globalRate.Close(created.SessionID, "client_closed")
	}
	if _, err := globalRate.Create(webInput("last-user", "last-resource")); !errors.Is(err, ErrWebRateLimit) {
		t.Fatalf("global rate limit: %v", err)
	}
}

func TestWebDialCancellationAndAuditActivationFailure(t *testing.T) {
	m := NewManager(time.Minute, Hooks{WebConnected: func(_, _ string) error { return errors.New("audit database unavailable") }})
	input := WebDialInput{NodeID: "node", ServiceID: "service", ResourceID: "resource", UserID: "user", AuditID: "audit", RelayURL: "/relay", AuthenticatedAt: time.Now(), Endpoint: protocol.ServiceEndpoint{Type: "tcp", Host: "127.0.0.1", Port: 8080}}
	for _, host := range []string{"internal.example", "10.0.0.1"} {
		invalid := input
		invalid.Endpoint.Host = host
		if _, err := m.DialClient(context.Background(), invalid); err == nil {
			t.Fatalf("unapproved host %q accepted", host)
		}
	}
	if _, err := m.DialClient(context.Background(), input); !errors.Is(err, ErrAgentOffline) {
		t.Fatalf("offline Agent: %v", err)
	}
	commands := make(chan protocol.ControlMessage, 2)
	unregister := m.RegisterAgent("node", func(message protocol.ControlMessage) error { commands <- message; return nil }, func() {})
	defer unregister()
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if _, err := m.DialClient(ctx, input); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("dial cancellation: %v", err)
	}
	first := <-commands
	status, err := m.Get(first.SessionID, "")
	if err != nil || status.Status != "CLOSED" {
		t.Fatalf("cancelled Session: %+v %v", status, err)
	}
	if m.webActive != 0 {
		t.Fatalf("cancelled Session retained capacity: %d", m.webActive)
	}
	done := make(chan error, 1)
	go func() { _, err := m.DialClient(context.Background(), input); done <- err }()
	second := <-commands
	agent, peer := net.Pipe()
	defer peer.Close()
	// Either peer can be the second Attach. The activation hook runs on the
	// second peer, so this call may return before DialClient's Attach reaches it.
	_, _ = m.Attach(second.SessionID, second.Ticket, agent)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("dial succeeded despite audit failure")
		}
	case <-time.After(time.Second):
		t.Fatal("dial blocked after audit failure")
	}
	if m.webActive != 0 {
		t.Fatalf("failed audit retained capacity: %d", m.webActive)
	}
}

func TestWebTunnelHint(t *testing.T) {
	m := NewManager(time.Minute, Hooks{})
	commands := make(chan protocol.ControlMessage, 2)
	defer m.RegisterAgent("node", func(msg protocol.ControlMessage) error {
		if msg.Type == protocol.ControlOpenTunnel {
			commands <- msg
		}
		return nil
	}, func() {})()
	for _, resource := range []string{"", "browser"} {
		in := webInput("user", resource)
		result, err := m.Create(in)
		if err != nil {
			t.Fatal(err)
		}
		if cmd := <-commands; cmd.WebTunnel != (resource != "") {
			t.Fatalf("wrong web flag for resource %q", resource)
		}
		m.Close(result.SessionID, "client_closed")
	}
}
