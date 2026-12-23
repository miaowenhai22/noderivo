package control

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/miaonex/noderivo/internal/gateway"
)

func TestGatewayDiscoveryFallback(t *testing.T) {
	for _, tc := range []struct {
		code int
		mode string
		ok   bool
	}{{200, "auto", true}, {404, "auto", true}, {405, "auto", true}, {404, "a", false}, {200, "a", false}, {503, "auto", false}, {403, "auto", false}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/agent/gateways" || r.Header.Get("Authorization") != "Bearer fixture" {
				t.Error("unauthorized discovery")
			}
			w.WriteHeader(tc.code)
			json.NewEncoder(w).Encode([]gateway.Candidate{})
		}))
		r := Runner{selector: &gateway.Selector{}, BaseURL: srv.URL, Token: "fixture"}
		got, e := r.pick(t.Context(), tc.mode)
		srv.Close()
		if (e == nil) != tc.ok || got != "" {
			t.Fatal(tc, e)
		}
	}
}
