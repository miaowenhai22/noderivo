//go:build linux

package collector

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/miaonex/noderivo/internal/protocol"
)

func TestProcTCPAddress(t *testing.T) {
	for raw, expected := range map[string]string{
		"00000000":                         "0.0.0.0",
		"0100007F":                         "127.0.0.1",
		"00000000000000000000000001000000": "::1",
	} {
		got, ok := procTCPAddress(raw)
		if !ok || got != expected {
			t.Errorf("address %s = %q, %v", raw, got, ok)
		}
	}
}

func TestProbeContainerHTTPUsesDockerTarget(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead || r.URL.Path != "/" {
			t.Errorf("unexpected probe: %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	defer upstream.Close()
	var port int
	if _, err := fmt.Sscanf(strings.TrimPrefix(upstream.URL, "http://127.0.0.1:"), "%d", &port); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/containers/" + strings.Repeat("a", 64) + "/json":
			_, _ = w.Write([]byte(`{"State":{"Status":"running","Running":true},"HostConfig":{"NetworkMode":"bridge"},"NetworkSettings":{"Networks":{"bridge":{"IPAddress":"127.0.0.1"}}}}`))
		case "/containers/json":
			_, _ = fmt.Fprintf(w, `[{"Id":%q,"Names":["/fixture"],"Image":"fixture","State":"running","Created":1,"Ports":[{"PrivatePort":%d,"Type":"tcp"}]}]`, strings.Repeat("a", 64), port)
		case "/services":
			http.NotFound(w, r) // A worker Docker daemon has no manager service list.
		default:
			t.Errorf("unexpected Docker API path: %s", r.URL.Path)
		}
	})}
	go func() { _ = server.Serve(listener) }()
	defer func() { _ = server.Shutdown(context.Background()) }()
	if got := probeContainerHTTP(socket, strings.Repeat("a", 64), port); got != "http/1.1" {
		t.Fatalf("HTTP response not recognized: %q", got)
	}
	module := collectDockerWithProbes(socket, make(map[string]httpProbeResult))
	if !module.Success || module.Data == nil || len(module.Data.Containers) != 1 || len(module.Data.Containers[0].TCPEndpoints) != 1 || module.Data.Containers[0].TCPEndpoints[0].WebProtocol != "http/1.1" {
		t.Fatalf("HTTP evidence missing from Agent report: %+v", module)
	}
}

func TestSwarmSnapshotUsesServiceStatusForReplicatedAndGlobal(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "docker.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var missingStatus atomic.Bool
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/services":
			if r.URL.Query().Get("status") != "true" {
				t.Error("service status was not requested")
			}
			if missingStatus.Load() {
				_, _ = w.Write([]byte(`[{"ID":"global1234567890","Spec":{"Name":"agent","Mode":{"Global":{}}}}]`))
				return
			}
			_, _ = w.Write([]byte(`[{"ID":"service1234567890","Spec":{"Name":"app","Mode":{"Replicated":{}}},"ServiceStatus":{"DesiredTasks":2,"RunningTasks":1}},{"ID":"global1234567890","Spec":{"Name":"agent","Mode":{"Global":{}}},"ServiceStatus":{"DesiredTasks":3,"RunningTasks":2}}]`))
		default:
			http.NotFound(w, r)
		}
	})}
	go func() { _ = server.Serve(listener) }()
	defer func() { _ = server.Shutdown(context.Background()) }()
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}
	snapshot := &protocol.DockerSnapshot{}
	collectSwarmServices(client, snapshot)
	if !snapshot.SwarmComplete || len(snapshot.SwarmServices) != 2 || snapshot.SwarmServices[0].Desired != 2 || snapshot.SwarmServices[0].Running != 1 || snapshot.SwarmServices[1].Desired != 3 || snapshot.SwarmServices[1].Running != 2 {
		t.Fatalf("snapshot: %+v", snapshot)
	}
	missingStatus.Store(true)
	snapshot = &protocol.DockerSnapshot{}
	collectSwarmServices(client, snapshot)
	if snapshot.SwarmComplete || len(snapshot.SwarmServices) != 0 {
		t.Fatalf("incomplete status accepted: %+v", snapshot)
	}
}

func TestLiveDockerListenDiscovery(t *testing.T) {
	name := os.Getenv("NODERIVO_TEST_LISTENER_CONTAINER_NAME")
	if name == "" {
		t.Skip("set a running Docker listener container name")
	}
	socket := os.Getenv("NODERIVO_TEST_DOCKER_SOCKET")
	if socket == "" {
		socket = "/var/run/docker.sock"
	}
	module := collectDocker(socket)
	if !module.Success || module.Data == nil {
		t.Fatalf("Docker snapshot unavailable: %+v", module.ModuleState)
	}
	for _, container := range module.Data.Containers {
		if container.Name != name {
			continue
		}
		if container.EndpointScan != "complete" {
			t.Fatalf("LISTEN read unavailable: %+v", container)
		}
		for _, endpoint := range container.TCPEndpoints {
			if endpoint.Port == 9090 && endpoint.Source == "listening" {
				return
			}
		}
		t.Fatalf("unexposed 9090/TCP listener missing: %+v", container.TCPEndpoints)
	}
	t.Fatalf("listener container %q missing", name)
}
