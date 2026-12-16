package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/miaonex/noderivo/server/internal/tunnel"
)

func TestWebDialFailureReason(t *testing.T) {
	for err, want := range map[error]string{
		tunnel.ErrOfficialQuota: "official_workspace_quota",
		tunnel.ErrAgentOffline:  "agent_offline",
		tunnel.ErrWebLimit:      "web_limit",
		tunnel.ErrWebRateLimit:  "web_rate_limit",
		tunnel.ErrUserRevoked:   "user_revoked",
		errors.New("unknown"):   "dial_failed",
	} {
		if got := webDialFailureReason(fmt.Errorf("create: %w", err)); got != want {
			t.Errorf("%v: got %s, want %s", err, got, want)
		}
	}
}

func TestGatewayWebBusyDistinctFromOfficialQuota(t *testing.T) {
	for _, want := range []error{tunnel.ErrWebLimit, tunnel.ErrWebRateLimit, tunnel.ErrOfficialQuota} {
		t.Run(want.Error(), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if want == tunnel.ErrOfficialQuota {
					http.Error(w, "official workspace quota reached", 429)
					return
				}
				writeJSON(w, 429, edgeReply{DialError: webDialFailureReason(want)})
			}))
			defer srv.Close()
			e := browserEdge{client: srv.Client(), controller: srv.URL}
			ctx := context.WithValue(context.Background(), permitContextKey{}, edgeRequest{})
			if _, err := e.dial(ctx, "", ""); !errors.Is(err, want) {
				t.Fatalf("dial: got %v, want %v", err, want)
			}
		})
	}
}
