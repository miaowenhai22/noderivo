package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"reflect"
	"strconv"
	"testing"
	"time"
)

type cancellationTunnel struct {
	done    chan error
	stopped chan struct{}
}

func (t *cancellationTunnel) Done() <-chan error  { return t.done }
func (t *cancellationTunnel) ErrorOutput() string { return "" }
func (t *cancellationTunnel) LocalPort() int      { return 49152 }
func (t *cancellationTunnel) Stop() error {
	close(t.stopped)
	return nil
}

type cancellationTransport struct {
	tunnel  *cancellationTunnel
	started chan struct{}
}

func (t *cancellationTransport) Start(context.Context, ConnectPlan, int) (Tunnel, error) {
	close(t.started)
	return t.tunnel, nil
}

func TestSSHArgumentsBindOnlyIPv4Loopback(t *testing.T) {
	var plan ConnectPlan
	plan.Transport.HostAlias = "tokyo-1"
	plan.Target.Host = "127.0.0.1"
	plan.Target.Port = 15432
	want := []string{"-N", "-T", "-o", "ExitOnForwardFailure=yes", "-L", "127.0.0.1:15433:127.0.0.1:15432", "tokyo-1"}
	if got := sshArguments(plan, 15433); !reflect.DeepEqual(got, want) {
		t.Fatalf("arguments = %#v, want %#v", got, want)
	}
}

func TestTunnelArgumentsAllowOSAllocatedPortAndJSON(t *testing.T) {
	selector, nodeID, placementID, port, jsonOutput, err := parseTunnelArgs([]string{"connect", "server-a:ssh", "--local-port", "0", "--json"})
	if err != nil || selector != "server-a:ssh" || nodeID != "" || placementID != "" || port != 0 || !jsonOutput {
		t.Fatalf("parsed = %q, %q, %q, %d, %t, %v", selector, nodeID, placementID, port, jsonOutput, err)
	}
	if _, _, _, _, _, err := parseTunnelArgs([]string{"connect", "server-a:ssh", "--local-port", "-1"}); err == nil {
		t.Fatal("expected negative local port to be rejected")
	}
	_, nodeID, placementID, _, _, err = parseTunnelArgs([]string{"connect", "postgres:postgres", "--node", "node-a", "--placement", "placement-a"})
	if err != nil || nodeID != "node-a" || placementID != "placement-a" {
		t.Fatalf("target = %q, %q, %v", nodeID, placementID, err)
	}
}

func TestTunnelJSONIncludesStableReadyAndSessionFields(t *testing.T) {
	var plan ConnectPlan
	plan.Node.ID, plan.Node.Name = "node-1", "device-a"
	plan.Service.ID, plan.Service.Name, plan.Service.Slug, plan.Service.Type = "service-1", "SSH", "ssh", "ssh"
	var output bytes.Buffer
	if err := writeTunnelJSON(&output, "ready", plan, 49152, ""); err != nil {
		t.Fatal(err)
	}
	if err := writeTunnelJSON(&output, "session", plan, 49152, "session-1"); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&output)
	var ready, session map[string]any
	if err := decoder.Decode(&ready); err != nil {
		t.Fatal(err)
	}
	if err := decoder.Decode(&session); err != nil {
		t.Fatal(err)
	}
	if ready["local_host"] != "127.0.0.1" || ready["local_port"] != float64(49152) || ready["node"] != "device-a" || ready["resource"] != "ssh" || ready["action"] != "ssh" || ready["session_id"] != nil {
		t.Fatalf("ready event = %#v", ready)
	}
	if session["event"] != "session" || session["session_id"] != "session-1" {
		t.Fatalf("session event = %#v", session)
	}
}

func TestRelayTunnelStopsOnApplicationContextCancellation(t *testing.T) {
	t.Setenv("NODERIVO_SKIP_UPDATE_CHECK", "1")
	ctx, cancel := context.WithCancel(context.Background())
	transport := &cancellationTransport{
		tunnel:  &cancellationTunnel{done: make(chan error), stopped: make(chan struct{})},
		started: make(chan struct{}),
	}
	var plan ConnectPlan
	plan.Transport.Type = "relay"
	plan.Node.Name = "device-a"
	plan.Service.Name, plan.Service.Slug = "SSH", "ssh"
	app := &App{Version: "test", Out: io.Discard, Err: io.Discard, Transport: transport, Context: ctx}
	result := make(chan error, 1)
	go func() { result <- app.relayTunnel(&Client{}, plan, 0, false) }()
	select {
	case <-transport.started:
	case <-time.After(time.Second):
		t.Fatal("transport did not start")
	}
	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("relay tunnel cancellation = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("relay tunnel did not return after cancellation")
	}
	select {
	case <-transport.tunnel.stopped:
	default:
		t.Fatal("tunnel was not stopped")
	}
}

func TestSSHTransportRejectsNonLoopbackTarget(t *testing.T) {
	var plan ConnectPlan
	plan.Transport.Type = "ssh"
	plan.Transport.HostAlias = "tokyo-1"
	plan.Target.Host = "10.0.0.5"
	plan.Target.Port = 5432
	if _, err := (SSHTransport{Binary: "/usr/bin/false"}).Start(context.Background(), plan, 15432); err == nil {
		t.Fatal("expected non-loopback target to be rejected")
	}
}

func TestSSHAgentArgumentsAreRestricted(t *testing.T) {
	var plan ConnectPlan
	plan.Transport.Type = "ssh-agent"
	plan.Transport.HostAlias = "qa-jump"
	plan.Transport.AgentPath = "/usr/local/bin/noderivo-agent"
	plan.Transport.ContainerID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	plan.Target.Port = 5432
	want := []string{"-T", "-o", "ExitOnForwardFailure=yes", "qa-jump", "/usr/local/bin/noderivo-agent", "proxy", "--container", plan.Transport.ContainerID, "--port", "5432", "--check"}
	if got := sshAgentArguments(plan, true); !reflect.DeepEqual(got, want) {
		t.Fatalf("arguments = %#v, want %#v", got, want)
	}
	if err := validateSSHAgentPlan(plan, 15432); err != nil {
		t.Fatal(err)
	}
	plan.Transport.ContainerID = "$(unsafe)000"
	if err := validateSSHAgentPlan(plan, 15432); err == nil {
		t.Fatal("expected unsafe container ID to be rejected")
	}
}

func TestChooseLocalPortSkipsOccupiedPreferredPort(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	occupied := listener.Addr().(*net.TCPAddr).Port

	selected, err := chooseLocalPort(occupied)
	if err != nil {
		t.Fatal(err)
	}
	if selected == occupied {
		t.Fatalf("selected occupied port %d", occupied)
	}
	probe, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(selected)))
	if err != nil {
		t.Fatalf("selected port %d is unavailable: %v", selected, err)
	}
	probe.Close()
}

func TestNormalizeServerRequiresHTTPSOutsideLoopback(t *testing.T) {
	if _, err := normalizeServer("http://deck.example.com"); err == nil {
		t.Fatal("expected non-local HTTP server to be rejected")
	}
	if value, err := normalizeServer("http://127.0.0.1:8080/"); err != nil || value != "http://127.0.0.1:8080" {
		t.Fatalf("local server = %q, %v", value, err)
	}
	if value, err := normalizeServer("https://deck.example.com/"); err != nil || value != "https://deck.example.com" {
		t.Fatalf("HTTPS server = %q, %v", value, err)
	}
}

func TestDefaultServerUsesEnvironment(t *testing.T) {
	t.Setenv("NODERIVO_SERVER_URL", "https://deck.example.com")
	value, err := defaultServer()
	if err != nil || value != "https://deck.example.com" {
		t.Fatalf("default server = %q, %v", value, err)
	}
}
