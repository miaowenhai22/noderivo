package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miaonex/noderivo/server/internal/domain"
	"github.com/miaonex/noderivo/server/internal/tunnel"
)

func scheduledAPI(t *testing.T, settings map[string]string) *API {
	t.Helper()
	a := &API{logger: slog.New(slog.NewTextHandler(io.Discard, nil)), gateways: map[string]tunnel.Gateway{}, tunnels: tunnel.NewManager(time.Minute, tunnel.Hooks{}), access: &accessRegistry{sessions: map[string]*accessSession{}}}
	for name, id := range map[string]string{"default": "a", "shared/b": "b", "shared/c": "c", "11111111-1111-4111-8111-111111111111": "private"} {
		key := strings.Repeat(id, 32)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if id == "private" || r.Header.Get("Authorization") != "Bearer "+key || r.URL.Path != "/api/v1/gateway/stats" {
				t.Error("invalid probe")
				http.Error(w, "denied", 403)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{"id": id, "active": 1, "peers": map[string]bool{"b": id == "c"}, "peer_ms": map[string]int{"b": 4}})
		}))
		t.Cleanup(srv.Close)
		a.gateways[name] = tunnel.Gateway{ID: id, Region: id, Origin: srv.URL, Key: key, Mesh: "mesh", Zone: "r.lab.test"}
	}
	if err := a.ConfigureScheduling(func(k string) string { return settings[k] }); err != nil {
		t.Fatal(err)
	}
	return a
}
func putPolicy(a *API, id, body string) int {
	req := httptest.NewRequest("PUT", "/", strings.NewReader(body))
	req.SetPathValue("gateway", id)
	req = req.WithContext(context.WithValue(req.Context(), userKey{}, domain.User{ID: "owner", Role: "admin", WorkspaceID: "space"}))
	res := httptest.NewRecorder()
	a.setGatewayPriority(res, req)
	return res.Code
}
func TestPolicyLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policies.json")
	env := map[string]string{"NODERIVO_SCHEDULER_FILE": path}
	a := scheduledAPI(t, env)
	for _, body := range []string{`{}`, `{"weight":0}`, `{"priority":1001}`, `{"capacity":-1}`, `{"mesh":"evil"}`, `{"automatic":null}`} {
		if putPolicy(a, "a", body) != 400 {
			t.Fatal(body)
		}
	}
	if putPolicy(a, "private", `{"priority":0}`) != 404 {
		t.Fatal("cross-workspace update")
	}
	var wg sync.WaitGroup
	for _, body := range []string{`{"weight":7}`, `{"priority":52}`, `{"capacity":23}`, `{"maintenance":true}`, `{"automatic":false}`} {
		wg.Go(func() {
			if putPolicy(a, "a", body) != 204 {
				t.Error("policy change failed")
			}
		})
	}
	wg.Wait()
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0600 {
		t.Fatal("policy permissions")
	}
	b := scheduledAPI(t, env)
	g := b.gateways["default"]
	want := gatewayPolicy{Weight: 7, Priority: 52, Capacity: 23, Maintenance: true}
	if b.scheduler.get(g) != want || b.tunnels.GatewayLimit(g) != 0 {
		t.Fatal("failed to restore policy")
	}
	if putPolicy(b, "a", `{"maintenance":false}`) != 204 || b.tunnels.GatewayLimit(g) != 23 {
		t.Fatal("capacity not restored")
	}
	b.scheduler.file = filepath.Join(path, "missing")
	if putPolicy(b, "a", `{"maintenance":true}`) != 500 || b.tunnels.GatewayLimit(g) != 23 {
		t.Fatal("partial policy write")
	}
	for _, bad := range []string{"short", g.Key} {
		if b.ConfigureScheduling(func(k string) string {
			if k == "NODERIVO_INGRESS_KEY" {
				return bad
			}
			return ""
		}) == nil {
			t.Fatal("invalid ingress key")
		}
	}
}
func TestRegionalIngress(t *testing.T) {
	key := strings.Repeat("x", 32)
	a := scheduledAPI(t, map[string]string{"NODERIVO_INGRESS_KEY": key})
	host := "r-" + strings.Repeat("e", 32) + ".r.lab.test"
	request := func(name, region, token, secret, want string, status int) string {
		t.Helper()
		req := httptest.NewRequest("GET", "/api/v1/gateway/ingress?"+url.Values{"host": {name}, "region": {region}, "affinity": {token}}.Encode(), nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		res := httptest.NewRecorder()
		a.ingress(res, req)
		if res.Code != status || res.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status %d want %d", res.Code, status)
		}
		if status != 200 {
			return ""
		}
		var result struct{ ID, Affinity string }
		if json.Unmarshal(res.Body.Bytes(), &result) != nil || result.ID != want || strings.Contains(res.Body.String(), secret) {
			t.Fatalf("unexpected placement %s want %s", result.ID, want)
		}
		return result.Affinity
	}
	request(host, "a", "", "", "", 401)
	request("console.lab.test", "a", "", key, "", 400)
	request(host+".invalid", "a", "", key, "", 503)
	token := request(host, "a", "", key, "a", 200)
	request(host, "b", token, key, "a", 200)
	request(host, "b", token+"0", key, "b", 200)
	request(strings.Replace(host, "e", "d", 1), "b", token, key, "b", 200)
	request(host, "b", a.scheduler.sign(host, "a", strconv.FormatInt(time.Now().Unix()-1, 10)), key, "b", 200)
	if putPolicy(a, "a", `{"capacity":1}`) != 204 {
		t.Fatal("capacity")
	}
	request(host, "b", token, key, "b", 200)
	putPolicy(a, "a", `{"capacity":100}`)
	rid, _ := resourceFromHost(host, "r.lab.test")
	a.access.sessions["sid"] = &accessSession{routingNode: "node", workspaceID: "space", resourceID: rid, gatewayOrigin: a.gateways["default"].Origin, lastUsed: time.Now(), expires: time.Now().Add(time.Minute)}
	off := a.tunnels.RegisterRoute("node", "b", false, nil, func() {})
	defer off()
	request(host, "a", token, key, "b", 200)
	request(host, "c", "", key, "c", 200)
	putPolicy(a, "c", `{"automatic":false}`)
	request(host, "c", "", key, "b", 200)
	putPolicy(a, "b", `{"maintenance":true}`)
	request(host, "c", "", key, "", 503)
}
