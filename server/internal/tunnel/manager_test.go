package tunnel

import (
	"context"
	"errors"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/miaonex/noderivo/internal/gateway"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
)

func TestCloseUserRevokesOnlyOwnedSessions(t *testing.T) {
	manager := NewManager(time.Minute, Hooks{})
	unregister := manager.RegisterAgent("node-1", func(protocol.ControlMessage) error { return nil }, func() {})
	defer unregister()
	oldAuthentication := time.Now()
	create := func(user, token string) CreateResult {
		result, err := manager.Create(CreateInput{NodeID: "node-1", ServiceID: "service-1", AuditID: "audit-1", TokenID: token, UserID: user, RelayURL: "/relay", Endpoint: protocol.ServiceEndpoint{Type: "tcp", Host: "127.0.0.1", Port: 5432}, AuthenticatedAt: oldAuthentication})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	first, second := create("user-1", "token-1"), create("user-2", "token-2")
	manager.CloseUser("user-1", "account_disabled")
	status, err := manager.Get(first.SessionID, "token-1")
	if err != nil || status.Status != "CLOSED" || status.CloseReason != "account_disabled" {
		t.Fatalf("owned Session remained active: %+v %v", status, err)
	}
	status, err = manager.Get(second.SessionID, "token-2")
	if err != nil || status.Status != "WAITING_AGENT" {
		t.Fatalf("other Session changed: %+v %v", status, err)
	}
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	if _, err := manager.Attach(first.SessionID, first.CLITicket, left); !errors.Is(err, ErrTicket) {
		t.Fatalf("revoked ticket accepted: %v", err)
	}
	if _, err := manager.Create(CreateInput{NodeID: "node-1", ServiceID: "service-1", AuditID: "audit-old", TokenID: "token-old", UserID: "user-1", AuthenticatedAt: oldAuthentication}); !errors.Is(err, ErrUserRevoked) {
		t.Fatalf("in-flight request survived revocation: %v", err)
	}
	if _, err := manager.Create(CreateInput{NodeID: "node-1", ServiceID: "service-1", AuditID: "audit-new", TokenID: "token-new", UserID: "user-1", AuthenticatedAt: time.Now(), RelayURL: "/relay", Endpoint: protocol.ServiceEndpoint{Type: "tcp", Host: "127.0.0.1", Port: 5432}}); err != nil {
		t.Fatalf("new authentication rejected: %v", err)
	}
}

func TestCloseTokenRevokesOnlyItsConnectionsAndInFlightRequests(t *testing.T) {
	manager := NewManager(time.Minute, Hooks{})
	unregister := manager.RegisterAgent("node-1", func(protocol.ControlMessage) error { return nil }, func() {})
	defer unregister()
	oldAuthentication := time.Now()
	create := func(token string, authenticatedAt time.Time) (CreateResult, error) {
		return manager.Create(CreateInput{NodeID: "node-1", ServiceID: "service-1", TokenID: token, UserID: "user-1", RelayURL: "/relay", Endpoint: protocol.ServiceEndpoint{Type: "tcp", Host: "127.0.0.1", Port: 5432}, AuthenticatedAt: authenticatedAt})
	}
	first, err := create("token-1", oldAuthentication)
	if err != nil {
		t.Fatal(err)
	}
	second, err := create("token-2", oldAuthentication)
	if err != nil {
		t.Fatal(err)
	}
	cli, peer := net.Pipe()
	defer peer.Close()
	done, err := manager.Attach(first.SessionID, first.CLITicket, cli)
	if err != nil {
		t.Fatal(err)
	}
	manager.CloseToken("token-1", "cli_logout")
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("active Relay peer remained open after logout")
	}
	status, _ := manager.Get(first.SessionID, "token-1")
	if status.Status != "CLOSED" || status.CloseReason != "cli_logout" {
		t.Fatalf("logout left token-1 connection: %+v", status)
	}
	status, _ = manager.Get(second.SessionID, "token-2")
	if status.Status != "WAITING_AGENT" {
		t.Fatalf("logout closed another token: %+v", status)
	}
	if _, err := create("token-1", oldAuthentication); !errors.Is(err, ErrUserRevoked) {
		t.Fatalf("old token request survived logout: %v", err)
	}
}

func TestCloseConsoleRevokesBrowserApprovedConnections(t *testing.T) {
	manager := NewManager(time.Minute, Hooks{})
	unregister := manager.RegisterAgent("node-1", func(protocol.ControlMessage) error { return nil }, func() {})
	defer unregister()
	oldAuthentication := time.Now()
	create := func(consoleHash string, authenticatedAt time.Time) (CreateResult, error) {
		return manager.Create(CreateInput{NodeID: "node-1", ServiceID: "service-1", TokenID: "token-1", UserID: "user-1", ConsoleHash: consoleHash, RelayURL: "/relay", Endpoint: protocol.ServiceEndpoint{Type: "tcp", Host: "127.0.0.1", Port: 5432}, AuthenticatedAt: authenticatedAt})
	}
	first, err := create("console-1", oldAuthentication)
	if err != nil {
		t.Fatal(err)
	}
	second, err := create("console-2", oldAuthentication)
	if err != nil {
		t.Fatal(err)
	}
	cli, peer := net.Pipe()
	defer peer.Close()
	done, err := manager.Attach(first.SessionID, first.CLITicket, cli)
	if err != nil {
		t.Fatal(err)
	}
	manager.CloseConsole("console-1", "console_logout")
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("approved Relay connection remained open after Console logout")
	}
	status, _ := manager.Get(first.SessionID, "token-1")
	if status.Status != "CLOSED" || status.CloseReason != "console_logout" {
		t.Fatalf("Console logout left connection: %+v", status)
	}
	status, _ = manager.Get(second.SessionID, "token-1")
	if status.Status != "WAITING_AGENT" {
		t.Fatalf("Console logout closed another login's connection: %+v", status)
	}
	if _, err := create("console-1", oldAuthentication); !errors.Is(err, ErrUserRevoked) {
		t.Fatalf("in-flight approved request survived Console logout: %v", err)
	}
}

func TestRelaySessionUsesRoleBoundSingleUseTickets(t *testing.T) {
	connected := make(chan string, 1)
	finalized := make(chan struct {
		up, down int64
	}, 1)
	manager := NewManager(time.Minute, Hooks{
		Connected: func(_, _, sessionID string) { connected <- sessionID },
		Finalized: func(_, _, _, _ string, up, down int64) {
			finalized <- struct{ up, down int64 }{up: up, down: down}
		},
	})
	commands := make(chan protocol.ControlMessage, 1)
	unregister := manager.RegisterAgent("node-1", func(message protocol.ControlMessage) error { commands <- message; return nil }, func() {})
	defer unregister()
	created, err := manager.Create(CreateInput{NodeID: "node-1", ServiceID: "service-1", AuditID: "audit-1", TokenID: "token-1", RelayURL: "/relay", Endpoint: protocol.ServiceEndpoint{Type: "tcp", Host: "127.0.0.1", Port: 5432}})
	if err != nil {
		t.Fatal(err)
	}
	command := <-commands
	if command.Type != protocol.ControlOpenTunnel || command.Ticket == "" || command.Ticket == created.CLITicket {
		t.Fatalf("invalid control command: %+v", command)
	}

	cliRelay, cliPeer := net.Pipe()
	agentRelay, agentPeer := net.Pipe()
	defer cliPeer.Close()
	defer agentPeer.Close()
	if _, err := manager.Attach(created.SessionID, created.CLITicket, cliRelay); err != nil {
		t.Fatal(err)
	}
	done, err := manager.Attach(created.SessionID, command.Ticket, agentRelay)
	if err != nil {
		t.Fatal(err)
	}
	if got := <-connected; got != created.SessionID {
		t.Fatalf("connected session = %q", got)
	}
	duplicate, duplicatePeer := net.Pipe()
	if _, err := manager.Attach(created.SessionID, created.CLITicket, duplicate); err == nil {
		t.Fatal("expected consumed CLI ticket to be rejected")
	}
	duplicate.Close()
	duplicatePeer.Close()

	go func() { _, _ = cliPeer.Write([]byte("request")) }()
	request := make([]byte, 7)
	if _, err := io.ReadFull(agentPeer, request); err != nil || string(request) != "request" {
		t.Fatalf("agent received %q, %v", request, err)
	}
	go func() { _, _ = agentPeer.Write([]byte("response")) }()
	response := make([]byte, 8)
	if _, err := io.ReadFull(cliPeer, response); err != nil || string(response) != "response" {
		t.Fatalf("CLI received %q, %v", response, err)
	}
	cliPeer.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("relay did not close")
	}
	select {
	case totals := <-finalized:
		if totals.up != 7 || totals.down != 8 {
			t.Fatalf("byte totals = %+v", totals)
		}
	case <-time.After(time.Second):
		t.Fatal("audit was not finalized")
	}
}

func TestCreateRejectsOfflineAgent(t *testing.T) {
	manager := NewManager(time.Minute, Hooks{})
	if _, err := manager.Create(CreateInput{NodeID: "offline"}); err != ErrAgentOffline {
		t.Fatalf("error = %v", err)
	}
}

func TestUpgradeAgentUsesControlConnection(t *testing.T) {
	manager := NewManager(time.Minute, Hooks{})
	commands := make(chan protocol.ControlMessage, 1)
	unregister := manager.RegisterAgent("node-1", func(message protocol.ControlMessage) error { commands <- message; return nil }, func() {})
	defer unregister()
	if err := manager.UpgradeAgent("node-1", "1.2.3+build"); err != nil {
		t.Fatal(err)
	}
	command := <-commands
	if command.Type != protocol.ControlUpgradeAgent || command.TargetVersion != "1.2.3+build" {
		t.Fatalf("upgrade command = %+v", command)
	}
}

func TestRevokeWorkspaceLeavesOtherUserConnections(t *testing.T) {
	m := NewManager(time.Minute, Hooks{})
	defer m.RegisterAgent("node", func(protocol.ControlMessage) error { return nil }, func() {})()
	start := time.Now()
	input := CreateInput{WorkspaceID: "a", UserID: "u", TokenID: "token", NodeID: "node", AuthenticatedAt: start}
	a, err := m.Create(input)
	if err != nil {
		t.Fatal(err)
	}
	input.WorkspaceID = "b"
	b, err := m.Create(input)
	if err != nil {
		t.Fatal(err)
	}
	m.CloseWorkspaceUser("a", "u", "member_removed")
	for id, want := range map[string]string{a.SessionID: "CLOSED", b.SessionID: "WAITING_AGENT"} {
		s, err := m.Get(id, "token")
		if err != nil || s.Status != want {
			t.Fatalf("%s: %v %v", id, s, err)
		}
	}
	input.WorkspaceID = "a"
	if _, err = m.Create(input); !errors.Is(err, ErrUserRevoked) {
		t.Fatal("stale authorization", err)
	}
}

func TestOfficialQuotaFollowsSelectedGateway(t *testing.T) {
	m := NewManager(time.Minute, Hooks{})
	commands := make(chan protocol.ControlMessage, 2)
	defer m.RegisterAgent("node", func(msg protocol.ControlMessage) error { commands <- msg; return nil }, func() {})()
	checkRelay := func(route Gateway, result CreateResult) {
		t.Helper()
		cmd := <-commands
		if cmd.GatewayOrigin != route.Origin || cmd.SessionID != result.SessionID {
			t.Fatal("incorrect Agent routing")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		endpoint, err := gateway.Endpoint(route.Origin, gateway.RelayPath)
		if err != nil {
			t.Fatal(err)
		}
		endpoint += "?session_id=" + result.SessionID
		agent, err := gateway.Dial(ctx, endpoint, cmd.Ticket)
		if err != nil {
			t.Fatal(err)
		}
		defer agent.CloseNow()
		client, err := gateway.Dial(ctx, endpoint, result.CLITicket)
		if err != nil {
			t.Fatal(err)
		}
		defer client.CloseNow()
		if err := client.Write(ctx, websocket.MessageBinary, []byte("test")); err != nil {
			t.Fatal(err)
		}
		if _, data, err := agent.Read(ctx); err != nil || string(data) != "test" {
			t.Fatalf("relay payload: %q %v", data, err)
		}
	}
	entered, release := make(chan struct{}), make(chan struct{})
	m.ConfigureOfficialQuota(1, func(ws string) (bool, error) {
		if ws == "first" {
			close(entered)
			<-release
		}
		return false, nil
	})
	input := CreateInput{WorkspaceID: "first", NodeID: "node", Gateway: &Gateway{Official: true}}
	done := make(chan error, 1)
	go func() { _, err := m.Create(input); done <- err }()
	<-entered
	web := input
	web.ResourceID = "resource"
	web.AuditID = "audit"
	web.UserID = "user"
	if result, err := m.Create(web); !errors.Is(err, ErrOfficialQuota) || result.SessionID != "" {
		t.Fatalf("concurrent Web reservation: %+v %v", result, err)
	}
	independent := input
	edge := httptest.NewServer(gateway.NewHandler("private-key"))
	defer edge.Close()
	independent.Gateway = &Gateway{Origin: edge.URL, Key: "private-key"}
	if result, err := m.Create(independent); result.SessionID == "" || err != nil {
		t.Fatalf("independent gateway did not reach reservation: %+v %v", result, err)
	} else {
		checkRelay(*independent.Gateway, result)
	}
	other := input
	other.WorkspaceID = "second"
	if result, err := m.Create(other); result.SessionID == "" || !errors.Is(err, ErrOfficialQuota) {
		t.Fatalf("separate workspace hourly check: %+v %v", result, err)
	}
	close(release)
	if err := <-done; !errors.Is(err, ErrOfficialQuota) {
		t.Fatal(err)
	}
	m.ConfigureOfficialQuota(1, func(string) (bool, error) { return true, nil })
	official := httptest.NewServer(gateway.NewHandler("official-key"))
	defer official.Close()
	input.Gateway = &Gateway{Official: true, Origin: official.URL, Key: "official-key"}
	if result, err := m.Create(input); result.SessionID == "" || err != nil {
		t.Fatalf("slot leaked: %+v %v", result, err)
	} else {
		checkRelay(*input.Gateway, result)
	}
}

func TestReservationCancellationAndExpiry(t *testing.T) {
	for _, reason := range []string{"expired", "cancelled"} {
		t.Run(reason, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer c.CloseNow()
				var in gateway.Reservation
				if wsjson.Read(r.Context(), c, &in) != nil {
					return
				}
				if reason == "cancelled" {
					cancel()
				} else {
					time.Sleep(350 * time.Millisecond)
				}
				wsjson.Write(r.Context(), c, gateway.Event{State: "reserved"})
			}))
			defer srv.Close()
			m := NewManager(time.Minute, Hooks{})
			defer m.RegisterAgent("node", func(protocol.ControlMessage) error { t.Error("dispatched after invalidation"); return nil }, func() {})()
			expiry := time.Now().Add(time.Minute)
			if reason == "expired" {
				expiry = time.Now().Add(200 * time.Millisecond)
			}
			res, err := m.Create(CreateInput{Setup: ctx, NodeID: "node", GrantUntil: expiry, Gateway: &Gateway{Origin: srv.URL, Key: "test"}, AuthenticatedAt: time.Now()})
			if err == nil || res.CLITicket != "" {
				t.Fatal("returned cancelled ticket")
			}
		})
	}
}
