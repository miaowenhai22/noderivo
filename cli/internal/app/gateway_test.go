package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/miaonex/noderivo/internal/gateway"
)

func TestGatewayDiscoveryAndSelection(t *testing.T) {
	t.Setenv("NODERIVO_CLI_GATEWAY", "")
	args, mode, err := gatewayArgs([]string{"connect", "server:ssh", "--gateway", "a", "--json"})
	if err != nil || !slices.Equal(args, []string{"connect", "server:ssh", "--json"}) || mode != "a" {
		t.Fatal(args, mode, err)
	}
	for _, invalid := range [][]string{{"--gateway"}, {"--gateway", "https://example.test"}, {"--gateway", "a", "--gateway", "b"}} {
		if _, _, err := gatewayArgs(invalid); err == nil {
			t.Fatal("invalid option accepted")
		}
	}
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.URL.Path != "/healthz" {
			t.Error("credentials leaked to probe")
		}
	}))
	defer endpoint.Close()
	for _, c := range []struct {
		mode   string
		status int
		choice string
		ok     bool
	}{
		{"", 200, "b", true}, {"a", 200, "a", true}, {"unknown", 200, "", false}, {"", 404, "", true}, {"b", 404, "", false}, {"", 503, "", false}, {"", 403, "", false},
	} {
		var posts atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v1/cli/gateways":
				if r.URL.Query().Get("service_id") != "service" {
					t.Error("missing service")
				}
				w.WriteHeader(c.status)
				json.NewEncoder(w).Encode([]gateway.Candidate{{ID: "a", Origin: endpoint.URL, Cross: true, PeerMS: 500}, {ID: "b", Origin: endpoint.URL}})
			case "/api/tunnel-sessions":
				if r.Header.Get("X-Noderivo-Gateway") != c.choice {
					t.Error("wrong gateway")
				}
				posts.Add(1)
				json.NewEncoder(w).Encode(TunnelSession{SessionID: "ok"})
			default:
				t.Error("unexpected request")
			}
		}))
		client := NewClient(Config{Server: srv.URL})
		client.gatewayMode = c.mode
		_, e := client.CreateTunnelSession(t.Context(), "service", 1234, "dev")
		srv.Close()
		if (e == nil) != c.ok || (posts.Load() == 1) != c.ok || posts.Load() > 1 {
			t.Fatalf("case %+v: %v, posts=%d", c, e, posts.Load())
		}
	}
}
