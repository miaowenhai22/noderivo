package collector

import "testing"

func TestExtractCaddyRoutesKeepsOnlyConnectionMetadata(t *testing.T) {
	config := map[string]any{"apps": map[string]any{"http": map[string]any{"servers": map[string]any{"srv0": map[string]any{
		"listen": []any{":443"},
		"routes": []any{map[string]any{
			"match":  []any{map[string]any{"host": []any{"deck.example.test"}}},
			"handle": []any{map[string]any{"handler": "reverse_proxy", "headers": map[string]any{"request": map[string]any{"set": map[string]any{"Authorization": []any{"secret"}}}}, "upstreams": []any{map[string]any{"dial": "127.0.0.1:8080"}}}},
		}},
	}}}}}
	routes := extractCaddyRoutes(config)
	if len(routes) != 1 || routes[0].Domains[0] != "deck.example.test" || routes[0].Listeners[0] != ":443" || routes[0].Upstreams[0] != "127.0.0.1:8080" {
		t.Fatalf("unexpected routes: %#v", routes)
	}
}
