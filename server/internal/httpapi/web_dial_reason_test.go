package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miaonex/noderivo/server/internal/store"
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
			ctx := context.WithValue(context.Background(), permitContextKey{}, dialPermit{lifetime: context.Background()})
			if _, err := e.dial(ctx, "", ""); !errors.Is(err, want) {
				t.Fatalf("dial: got %v, want %v", err, want)
			}
		})
	}
}

type countDialPosts int

func (n *countDialPosts) RoundTrip(*http.Request) (*http.Response, error) {
	*n++
	return &http.Response{StatusCode: http.StatusTooManyRequests, Body: http.NoBody}, nil
}

func TestOfficialDialPacing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var posts countDialPosts
		e := browserEdge{client: &http.Client{Transport: &posts}, controller: "http://controller.test"}
		pool := e.paceOfficialDials()
		start := time.Now()
		ctx := context.WithValue(t.Context(), permitContextKey{}, dialPermit{lifetime: t.Context()})
		pool(ctx, "", "")
		e.paceOfficialDials()(ctx, "", "")
		if posts != 2 || time.Since(start) != 0 {
			t.Fatal("first dials should be independent")
		}
		life, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		_, err := pool(context.WithValue(ctx, permitContextKey{}, dialPermit{lifetime: life}), "", "")
		if !errors.Is(err, context.DeadlineExceeded) || posts != 2 {
			t.Fatal("released permit reached controller")
		}
		before := time.Now()
		pool(ctx, "", "")
		if posts != 3 || time.Since(before) != 30*time.Millisecond {
			t.Fatal("second dial did not wait for reuse")
		}
		time.Sleep(time.Second)
		before = time.Now()
		pool(ctx, "", "")
		if posts != 4 || time.Since(before) != 0 {
			t.Fatal("unexpected delay after idle")
		}
	})
}

func TestWebRecheckFailureReason(t *testing.T) {
	for err, want := range map[error]string{
		context.Canceled:            "dial_canceled",
		context.DeadlineExceeded:    "dial_timeout",
		store.ErrNotFound:           "target_changed",
		errors.New("lookup failed"): "recheck_failed",
	} {
		if got := webRecheckFailureReason(fmt.Errorf("lookup: %w", err)); got != want {
			t.Errorf("got %s want %s", got, want)
		}
	}
}
