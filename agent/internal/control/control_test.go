package control

import "testing"

func TestWebSocketURLResolvesControllerPath(t *testing.T) {
	value, err := websocketURL("https://deck.example.com/base", "/api/tunnels/relay")
	if err != nil || value != "wss://deck.example.com/api/tunnels/relay" {
		t.Fatalf("WebSocket URL = %q, %v", value, err)
	}
}
