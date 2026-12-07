package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestResolveCapabilityBindsRequestedPlacement(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/cli/connect", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("selector") != "postgres:postgres" || r.URL.Query().Get("node_id") != "node-a" || r.URL.Query().Get("placement_id") != "placement-a" {
			t.Errorf("unbound query: %s", r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`{"component":{"id":"resource-a"},"capability":{"type":"postgres"},"placement":{"id":"placement-a","node_id":"node-a"},"transport":{"type":"relay"}}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	plan, err := NewClient(Config{Server: server.URL, Token: "token"}).ResolveCapabilityTarget(context.Background(), "postgres:postgres", "node-a", "placement-a")
	if err != nil || plan.Placement.ID != "placement-a" {
		t.Fatalf("plan = %+v, %v", plan, err)
	}
}

func TestResourceFirstCLIUsesCanonicalResourcesAndSelectors(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/cli/businesses", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer cli-secret" {
			t.Errorf("authorization = %q", r.Header.Get("Authorization"))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]any{{"id": "business-1", "slug": "orders", "name": "Orders", "resource_count": 1, "health": "HEALTHY"}}})
	})
	mux.HandleFunc("GET /api/v1/cli/resources", func(w http.ResponseWriter, r *http.Request) {
		if value := r.URL.Query().Get("business"); value != "" && value != "orders" {
			t.Errorf("business = %q", value)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"items": []map[string]any{{
				"id": "component-1", "slug": "production-db", "name": "Production DB", "display_name": "生产数据库", "kind": "postgres", "status": "RUNNING", "display_status": "RUNNING", "location_summary": "node-a / postgres-1",
				"capabilities": []map[string]string{{"id": "capability-1", "type": "postgres", "status": "AVAILABLE"}},
				"businesses":   []map[string]string{{"id": "business-1", "slug": "orders", "name": "Orders"}},
			}},
		})
	})
	mux.HandleFunc("GET /api/v1/cli/connect", func(w http.ResponseWriter, r *http.Request) {
		selector := r.URL.Query().Get("selector")
		if selector != "orders/production-db:postgres" && selector != "production-db:postgres" {
			t.Errorf("selector = %q", selector)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"business": map[string]string{"slug": "orders"}, "component": map[string]string{"id": "component-1", "slug": "production-db", "name": "Production DB"}, "capability": map[string]string{"id": "capability-1", "type": "postgres", "status": "AVAILABLE"}, "placement": map[string]string{"id": "placement-1", "node_id": "node-1", "node_name": "node-a", "runtime_type": "docker"}, "service_id": "component-1", "transport": map[string]string{"type": "relay"}, "target": map[string]any{"host": "postgres", "port": 5432}, "client": map[string]string{"scheme": "postgresql"}})
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	client := NewClient(Config{Server: server.URL, Token: "cli-secret"})
	businesses, err := client.Businesses(context.Background())
	if err != nil || len(businesses) != 1 || businesses[0].Slug != "orders" {
		t.Fatalf("businesses = %#v, %v", businesses, err)
	}
	resources, err := client.Resources(context.Background(), "orders")
	if err != nil || len(resources) != 1 || resources[0].Capabilities[0].Type != "postgres" || resources[0].Businesses[0].Slug != "orders" || resources[0].DisplayName != "生产数据库" || resources[0].LocationSummary != "node-a / postgres-1" {
		t.Fatalf("resources = %#v, %v", resources, err)
	}
	plan, err := client.ResolveCapability(context.Background(), "orders/production-db:postgres")
	if err != nil || plan.ServiceID != "component-1" || plan.Placement.NodeID != "node-1" || plan.Transport.Type != "relay" {
		t.Fatalf("plan = %#v, %v", plan, err)
	}
	direct, err := client.ResolveCapability(context.Background(), "production-db:postgres")
	if err != nil || direct.Component.ID != plan.Component.ID || direct.ServiceID != plan.ServiceID {
		t.Fatalf("direct plan = %#v, business plan = %#v, err=%v", direct, plan, err)
	}
}

func TestRelayURLStaysOnConfiguredServer(t *testing.T) {
	client := NewClient(Config{Server: "https://deck.example.com", Token: "token"})
	value, err := client.RelayURL("/api/tunnels/relay")
	if err != nil || value != "wss://deck.example.com/api/tunnels/relay" {
		t.Fatalf("relay URL = %q, %v", value, err)
	}
	if _, err := client.RelayURL("wss://attacker.example/relay"); err == nil {
		t.Fatal("expected cross-origin relay URL to be rejected")
	}
}

func TestUnauthorizedConnectSuggestsConfiguredServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
	}))
	defer server.Close()

	client := NewClient(Config{Server: server.URL, Token: "expired"})
	_, err := client.ResolveCapabilityTarget(context.Background(), "database:postgres", "node", "placement")
	want := "401 Unauthorized; run `noderivo login " + server.URL + "` again"
	if err == nil || err.Error() != want {
		t.Fatalf("authentication error = %v, want %q", err, want)
	}
}
