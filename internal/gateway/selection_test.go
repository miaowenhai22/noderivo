package gateway

import (
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestGatewaySelection(t *testing.T) {
	var unavailable atomic.Bool
	server := func(slow bool) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/healthz" || r.Header.Get("Authorization") != "" {
				t.Error("invalid probe")
			}
			if slow {
				time.Sleep(70 * time.Millisecond)
			} else if unavailable.Load() {
				w.WriteHeader(503)
			}
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	list := []Candidate{{ID: "primary", Origin: server(false)}, {ID: "standby", Origin: server(true)}}
	var s Selector
	check := func(mode, want string) {
		t.Helper()
		got, err := s.Pick(t.Context(), mode, list)
		if got != want || (err == nil) != (want != "") {
			t.Fatalf("%s want %q got %q: %v", mode, want, got, err)
		}
	}
	check("auto", "primary")
	unavailable.Store(true)
	check("primary,standby", "standby")
	unavailable.Store(false)
	check("primary", "")
	check("unknown", "")
	s.recent = nil
	check("auto", "standby")
	s.since = time.Now().Add(-time.Hour)
	check("auto", "primary")
	check("standby", "standby")
	list = []Candidate{}

	if _, err := s.Pick(t.Context(), "auto", list); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Pick(t.Context(), "standby", list); err == nil {
		t.Fatal("manual override silently downgraded")
	}
}

func TestRouteCostAndManualOverride(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer srv.Close()
	list := []Candidate{{ID: "a", Origin: srv.URL, PeerMS: 300, Cross: true}, {ID: "b", Origin: srv.URL}, {ID: "c", Origin: srv.URL, Load: 95, Weight: 10}}
	var s Selector
	if got, e := s.Pick(t.Context(), "auto", list); e != nil || got != "b" {
		t.Fatal(got, e)
	}
	d := s.Explain()
	if d.Selected != "b" || d.Reason != "lowest_cost" || len(d.Measurements) != 3 {
		t.Fatal(d)
	}
	list[1].ManualOnly = true
	if got, e := s.Pick(t.Context(), "auto", list); e != nil || got != "a" {
		t.Fatal(got, e)
	}
	if got, e := s.Pick(t.Context(), "b,a", list); e != nil || got != "b" || s.Explain().Reason != "manual_order" {
		t.Fatal(got, e)
	}
	list[0].ManualOnly = true
	list[2].ManualOnly = true
	if _, e := s.Pick(t.Context(), "auto", list); e == nil {
		t.Fatal("manual-only auto selection")
	}
}

func TestFeedbackAppliesToNextSession(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	list := []Candidate{{ID: "a", Origin: srv.URL}, {ID: "b", Origin: srv.URL, Priority: 100}}
	var s Selector
	if id, err := s.Pick(t.Context(), "auto", list); err != nil || id != "a" {
		t.Fatal(id, err)
	}
	s.ReportDialFailure("a")
	if id, err := s.Pick(t.Context(), "auto", list); err != nil || id != "b" {
		t.Fatal(id, err)
	}
}

// Separate rounds must measure the cost of opening a new tunnel even
// when a previous health request could have kept its TCP socket alive.
func TestProbeConnectionLifetime(t *testing.T) {
	var connections atomic.Int32
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	s.Start()
	defer s.Close()
	var sel Selector
	for n := int32(1); n <= 3; n++ {
		if _, err := sel.Pick(t.Context(), "auto", []Candidate{{ID: "node", Origin: s.URL}}); err != nil {
			t.Fatal(err)
		}
		if connections.Load() != n {
			t.Fatalf("round %d saw %d connections", n, connections.Load())
		}
	}
}
