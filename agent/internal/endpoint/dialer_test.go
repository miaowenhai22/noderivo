package endpoint

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
)

func TestTCPDialerAllowsOnlyLoopback(t *testing.T) {
	dialer := Dialer{Timeout: time.Second}
	if _, err := dialer.Dial(context.Background(), protocol.ServiceEndpoint{Type: "tcp", Host: "10.0.0.5", Port: 5432}); err == nil {
		t.Fatal("expected non-loopback target to be rejected")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	connection, err := dialer.Dial(context.Background(), protocol.ServiceEndpoint{Type: "tcp", Host: "127.0.0.1", Port: listener.Addr().(*net.TCPAddr).Port})
	if err != nil {
		t.Fatal(err)
	}
	connection.Close()
}

func TestDockerSocketFallbackRequiresAllowlistAndRunningContainer(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "nd-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	dockerPath, targetPath := filepath.Join(dir, "docker.sock"), filepath.Join(dir, "target.sock")
	dockerListener, err := net.Listen("unix", dockerPath)
	if err != nil {
		t.Fatal(err)
	}
	defer dockerListener.Close()
	var running atomic.Bool
	running.Store(true)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"State":{"Running":%t},"NetworkSettings":{"Networks":{"one":{"IPAddress":"127.0.0.2"}}}}`, running.Load())
	})}
	go server.Serve(dockerListener)
	defer server.Close()
	targetListener, err := net.Listen("unix", targetPath)
	if err != nil {
		t.Fatal(err)
	}
	defer targetListener.Close()
	containerID := strings.Repeat("a", 64)
	target := protocol.ServiceEndpoint{Type: "docker", ContainerID: containerID, Port: 45678, FallbackSocket: targetPath}
	if _, err := (Dialer{DockerSocket: dockerPath}).Dial(context.Background(), target); err == nil {
		t.Fatal("unapproved socket was dialed")
	}
	dialer := Dialer{DockerSocket: dockerPath, SocketAllowlist: map[string]struct{}{targetPath: {}}}
	conn, err := dialer.Dial(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	running.Store(false)
	if _, err := dialer.Dial(context.Background(), target); err == nil {
		t.Fatal("stopped Docker container used fallback")
	}
	if _, err := os.Stat(targetPath); err != nil {
		t.Fatal(err)
	}
}
