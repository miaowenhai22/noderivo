package control

import (
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
)

func TestWebSocketURLResolvesControllerPath(t *testing.T) {
	value, err := websocketURL("https://deck.example.com/base", "/api/tunnels/relay")
	if err != nil || value != "wss://deck.example.com/api/tunnels/relay" {
		t.Fatalf("WebSocket URL = %q, %v", value, err)
	}
}

type brokenRelay struct{ net.Conn }

func (brokenRelay) Read([]byte) (int, error) {
	return 0, fmt.Errorf("failed to read frame header: %w", io.EOF)
}

func TestActiveRelayEOFIsNotMissingService(t *testing.T) {
	target, client := net.Pipe()
	defer client.Close()
	relay, peer := net.Pipe()
	defer peer.Close()
	err := copyBoth(target, brokenRelay{relay})
	if !errors.Is(err, io.EOF) {
		t.Fatalf("lost relay error: %v", err)
	}
	if got := classifyTunnelError(err); got != "tunnel_failed" {
		t.Fatalf("relay EOF classified as %q", got)
	}
	for input, want := range map[string]string{"service not found": "service_not_found", "connection refused": "connection_refused", "container_not_running": "container_unavailable"} {
		if got := classifyTunnelError(errors.New(input)); got != want {
			t.Errorf("%q: got %s, want %s", input, got, want)
		}
	}
}
