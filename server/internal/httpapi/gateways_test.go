package httpapi

import (
	"context"
	"encoding/json"
	"github.com/miaonex/noderivo/server/internal/store"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
