package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miaonex/noderivo/server/internal/domain"
	"github.com/miaonex/noderivo/server/internal/store"
	"github.com/miaonex/noderivo/server/internal/tunnel"
)

func TestGatewayAssignments(t *testing.T) {
	const workspace = "11111111-1111-4111-8111-111111111111"
	defaultRoute := tunnel.Gateway{Official: true, Zone: "r.official.test", Origin: "https://gw.official.test", Key: strings.Repeat("a", 32)}
	custom := tunnel.Gateway{Zone: "r.customer.test", Origin: "https://gw.customer.test", Key: strings.Repeat("b", 32)}
	for _, tc := range []struct {
		name   string
		change func(*tunnel.Gateway)
		ok     bool
	}{
		{"distinct", func(g *tunnel.Gateway) {}, true},
		{"reuse identical assignment", func(g *tunnel.Gateway) { *g = defaultRoute }, true},
		{"conflicting ownership on same route", func(g *tunnel.Gateway) { *g = defaultRoute; g.Official = false }, false},
		{"shared machine credential", func(g *tunnel.Gateway) { g.Key = defaultRoute.Key }, false},
		{"gateway captured by wildcard", func(g *tunnel.Gateway) { g.Origin = "https://gw.r.official.test" }, false},
		{"cross gateway wildcard", func(g *tunnel.Gateway) { g.Zone = "gw.official.test" }, false},
		{"overlapping zones", func(g *tunnel.Gateway) { g.Zone = "inner." + defaultRoute.Zone }, false},
		{"console inside zone", func(g *tunnel.Gateway) { g.Zone = "platform.test" }, false},
		{"unprotected origin", func(g *tunnel.Gateway) { g.Origin = "http://gw.customer.test" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			route := custom
			tc.change(&route)
			data, err := json.Marshal(map[string]tunnel.Gateway{"default": defaultRoute, workspace: route})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "gateways.json")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			a := &API{consoleOrigin: "https://console.platform.test", accessZone: defaultRoute.Zone}
			err = a.LoadGateways(path)
			if (err == nil) != tc.ok {
				t.Fatalf("accepted=%v, want %v", err == nil, tc.ok)
			}
			if tc.ok && (*a.workspaceGateway(workspace) != route || *a.workspaceGateway("unassigned") != defaultRoute) {
				t.Fatal("incorrect gateway selection")
			}
		})
	}
}

func TestWorkspaceGatewayVisibilityAndWebBinding(t *testing.T) {
	defaultRoute := tunnel.Gateway{Origin: "https://jp.example", Zone: "r.jp.example", Key: strings.Repeat("a", 32)}
	shared := tunnel.Gateway{Origin: "https://cn.example", Zone: "r.cn.example", Key: strings.Repeat("b", 32)}
	private := tunnel.Gateway{Origin: "https://private.example", Zone: "r.private.example", Key: strings.Repeat("c", 32)}
	const ownerSpace = "11111111-1111-4111-8111-111111111111"
	data, err := json.Marshal(map[string]tunnel.Gateway{"default": defaultRoute, "shared/beijing": shared, ownerSpace: private})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "routes.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	a := &API{consoleOrigin: "https://console.example", accessZone: defaultRoute.Zone}
	if err := a.LoadGateways(path); err != nil {
		t.Fatal(err)
	}
	other := a.availableGateways("other")
	if len(other) != 2 || other[shared.Origin] != shared {
		t.Fatal("unexpected shared gateway catalog")
	}
	s := &accessSession{workspaceID: ownerSpace, gatewayOrigin: shared.Origin}
	if !a.assignedEdge(s, shared.Key) || a.assignedEdge(s, private.Key) || a.assignedEdge(s, defaultRoute.Key) {
		t.Fatal("Web handoff must use only the selected gateway")
	}
}

type gatewayPreferenceFixture struct {
	store.Store
	store.WorkspaceSettingsStore
	origin string
}

func (f *gatewayPreferenceFixture) EffectiveGatewayOrigin(context.Context, string, string) (string, error) {
	return f.origin, nil
}

func TestEffectiveGatewayQuotaOwnership(t *testing.T) {
	official := tunnel.Gateway{Origin: "https://official.test", Official: true}
	private := tunnel.Gateway{Origin: "https://tenant.test"}
	pref := &gatewayPreferenceFixture{}
	a := &API{store: pref, gateways: map[string]tunnel.Gateway{"default": official, "tenant": private}}
	for _, tc := range []struct {
		workspace, override string
		want                *tunnel.Gateway
	}{
		{"other", "", &official}, {"tenant", "", &private}, {"tenant", official.Origin, &official}, {"tenant", private.Origin, &private}, {"other", private.Origin, nil},
	} {
		pref.origin = tc.override
		g, err := a.nodeGateway(context.Background(), tc.workspace, "node")
		if tc.want == nil {
			if err == nil {
				t.Fatal("another workspace selected private route")
			}
			continue
		}
		if err != nil || g == nil || *g != *tc.want {
			t.Fatalf("route %v: %v %v", tc, g, err)
		}
	}
}

func TestHostedSingleGateway(t *testing.T) {
	const rid = "11111111-1111-4111-8111-111111111111"
	primary := tunnel.Gateway{Official: true, Origin: "https://gw.example.test", Key: strings.Repeat("a", 32)}
	other := tunnel.Gateway{Origin: "https://other.example.test", Zone: "r.other.example.test", Key: strings.Repeat("b", 32)}
	data, err := json.Marshal(map[string]tunnel.Gateway{"default": primary, "shared/other": other})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "routes.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	pref := &gatewayPreferenceFixture{}
	a := &API{store: pref, consoleOrigin: "https://console.noderivo.com", accessZone: "r.noderivo.com"}
	if err := a.LoadGateways(path); err != nil {
		t.Fatal(err)
	}
	g, err := a.nodeGateway(context.Background(), "space", "node")
	if err != nil || g == nil || g.Origin != primary.Origin || accessHost(rid, g.Zone) != "r-11111111111141118111111111111111.r.noderivo.com" {
		t.Fatal("unexpected default route or resource host")
	}
	pref.origin = other.Origin
	if g, err := a.nodeGateway(context.Background(), "space", "node"); err != nil || g == nil || *g != other {
		t.Fatal("explicit gateway must retain its own zone")
	}
	a.consoleOrigin = "https://console.example.test"
	if a.LoadGateways(path) == nil {
		t.Fatal("self-hosted deployment inherited official zone")
	}
}

func TestMeshAssignments(t *testing.T) {
	const tenant = "11111111-1111-4111-8111-111111111111"
	anchor := tunnel.Gateway{ID: "a", Mesh: "team", Origin: "https://a.test", Zone: "r.lab.test", Key: strings.Repeat("a", 32)}
	second := anchor
	second.ID = "b"
	second.Origin = "https://b.test"
	second.Key = strings.Repeat("b", 32)
	st := &gatewayPreferenceFixture{}
	a := &API{store: st, consoleOrigin: "https://console.lab.test", accessZone: anchor.Zone}
	load := func(other tunnel.Gateway) error {
		data, _ := json.Marshal(map[string]tunnel.Gateway{"default": anchor, tenant: other})
		path := filepath.Join(t.TempDir(), "mesh.json")
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return a.LoadGateways(path)
	}
	for _, change := range []func(*tunnel.Gateway){
		func(g *tunnel.Gateway) { g.ID = "a" }, func(g *tunnel.Gateway) { g.AgentOrigin = "https://a.test:443" },
		func(g *tunnel.Gateway) { g.AgentOrigin = "https://x.r.lab.test" }, func(g *tunnel.Gateway) { g.Key = anchor.Key },
		func(g *tunnel.Gateway) { g.Mesh = "" }, func(g *tunnel.Gateway) { g.Mesh = "foreign" },
		func(g *tunnel.Gateway) { g.Official = true }, func(g *tunnel.Gateway) { g.Zone = "other.test" },
	} {
		x := second
		change(&x)
		if load(x) == nil {
			t.Fatal("unsafe configuration accepted")
		}
	}
	if err := load(second); err != nil {
		t.Fatal(err)
	}
	s := &accessSession{gatewayOrigin: anchor.Origin, workspaceID: "unassigned"}
	if a.assignedEdge(s, second.Key) {
		t.Fatal("foreign edge")
	}
	s.workspaceID = tenant
	if !a.assignedEdge(s, second.Key) || !a.assignedEdge(s, anchor.Key) {
		t.Fatal("same authorized group")
	}
	check := func(agent bool, n int) {
		t.Helper()
		list, err := a.choices(t.Context(), tenant, "node", agent)
		if err != nil || len(list) != n {
			t.Fatalf("candidate count %d expected %d %v", len(list), n, err)
		}
		data, _ := json.Marshal(list)
		if strings.Contains(string(data), anchor.Key) || strings.Contains(string(data), second.Key) {
			t.Fatal("credential leak")
		}
	}
	check(true, 2)
	check(false, 2)
	st.origin = second.Origin
	check(true, 1)
	second.NoIngress = true
	if err := load(second); err != nil {
		t.Fatal(err)
	}
	check(false, 1)
	if a.assignedEdge(s, second.Key) {
		t.Fatal("Agent-only ingress")
	}
}

type interruptedSessionStore struct{ store.Store }

func (*interruptedSessionStore) GetSession(context.Context, string) (domain.Session, error) {
	return domain.Session{}, context.DeadlineExceeded
}

func TestInterruptedAccessCheck(t *testing.T) {
	a := &API{store: &interruptedSessionStore{}}
	session := &accessSession{expires: time.Now().Add(time.Hour)}
	if _, err := a.validateAccess(t.Context(), session); err == nil || permitStatus(err) != 503 {
		t.Fatal("authorization timeout must deny without clearing credentials")
	}
	session.expires = time.Now().Add(-time.Second)
	if _, err := a.validateAccess(t.Context(), session); err == nil || permitStatus(err) != 401 {
		t.Fatal("expired session must still be rejected")
	}
}

func TestIngressMustReachCurrentAgent(t *testing.T) {
	mgr := tunnel.NewManager(time.Minute, tunnel.Hooks{})
	api := &API{store: &gatewayPreferenceFixture{}, tunnels: mgr, gateways: map[string]tunnel.Gateway{}}
	// All three public endpoints respond. Only A can reach B via Peer.
	for _, id := range []string{"a", "b", "c"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/gateway/stats" || r.Header.Get("Authorization") != "Bearer "+id {
				t.Error("wrong endpoint or credential")
			}
			json.NewEncoder(w).Encode(map[string]any{"id": id, "peers": map[string]bool{"b": id == "a"}})
		}))
		t.Cleanup(srv.Close)
		label := "shared/" + id
		if id == "a" {
			label = "default"
		}
		api.gateways[label] = tunnel.Gateway{ID: id, Mesh: "lab", Origin: srv.URL, Key: id, Zone: "r.lab.test"}
	}
	off := mgr.RegisterRoute("node", "b", false, nil, func() {})
	list, err := api.choices(t.Context(), "space", "node", false)
	if err != nil {
		t.Fatal(err)
	}
	live := api.reachableIngress(t.Context(), "space", "node", list)
	if len(live) != 2 || live[0].ID != "a" || live[1].ID != "b" {
		t.Fatal("unhealthy directed path advertised")
	}
	off()
	if len(api.reachableIngress(t.Context(), "space", "node", list)) != 0 {
		t.Fatal("offline node has a route")
	}
}
