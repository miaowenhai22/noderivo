package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"golang.org/x/crypto/bcrypt"

	"github.com/miaonex/noderivo/internal/protocol"
	"github.com/miaonex/noderivo/server/internal/domain"
	"github.com/miaonex/noderivo/server/internal/store"
)

func TestNormalWebSocketCloseBecomesStreamEOF(t *testing.T) {
	err := normalizeRelayWebSocketError(websocket.CloseError{Code: websocket.StatusNormalClosure, Reason: "client closed"})
	if !errors.Is(err, io.EOF) {
		t.Fatalf("normal WebSocket close = %v", err)
	}
}

func TestDockerReportEndpointEvidenceValidation(t *testing.T) {
	container := protocol.Container{ContainerID: strings.Repeat("a", 64), Name: "db", TCPEndpoints: []protocol.TCPEndpoint{{Port: 5432, Source: "listening", Address: "0.0.0.0"}}}
	module := protocol.DockerModule{ModuleState: protocol.ModuleState{Success: true, Complete: true}, Data: &protocol.DockerSnapshot{Containers: []protocol.Container{container}}}
	if !validDockerModule(module) {
		t.Fatal("valid LISTEN evidence rejected")
	}
	module.Data.Containers[0].TCPEndpoints[0].Source = "reachable"
	if validDockerModule(module) {
		t.Fatal("Agent claimed unverified reachability")
	}
	module.Data.Containers[0].TCPEndpoints[0].Source = "listening"
	module.Data.Containers[0].TCPEndpoints[0].Address = "not-an-ip"
	if validDockerModule(module) {
		t.Fatal("invalid listen address accepted")
	}
}

func TestResourceVisibilityKeepsHiddenResourcesAddressableByFilter(t *testing.T) {
	items := []domain.Component{{ID: "visible"}, {ID: "hidden", Hidden: true}}
	if result := resourceVisibility(items, false, false); len(result) != 1 || result[0].ID != "visible" {
		t.Fatalf("default list: %+v", result)
	}
	if result := resourceVisibility(items, true, false); len(result) != 1 || result[0].ID != "hidden" {
		t.Fatalf("hidden list: %+v", result)
	}
	if result := resourceVisibility(items, false, true); len(result) != 2 {
		t.Fatalf("combined list: %+v", result)
	}
}

func TestChooseConnectPlacementRejectsAmbiguityAndCrossNode(t *testing.T) {
	placements := []domain.ComponentPlacement{
		{ID: "placement-a", NodeID: "node-a", Status: "RUNNING"},
		{ID: "placement-b", NodeID: "node-b", Status: "RUNNING"},
	}
	if _, err := chooseConnectPlacement(placements, "", ""); !errors.Is(err, store.ErrPlacementConflict) {
		t.Fatalf("ambiguous target = %v", err)
	}
	if target, err := chooseConnectPlacement(placements, "node-b", ""); err != nil || target.ID != "placement-b" {
		t.Fatalf("node-b target = %+v, %v", target, err)
	}
	if _, err := chooseConnectPlacement(placements, "node-a", "placement-b"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("cross-node target = %v", err)
	}
	if _, err := chooseConnectPlacement(placements, "", "stale-placement"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("stale target = %v", err)
	}
	placements[1].Status = "STOPPED"
	if target, err := chooseConnectPlacement(placements, "", ""); err != nil || target.ID != "placement-a" {
		t.Fatalf("single live target = %+v, %v", target, err)
	}
}

func TestUnsupportedDockerNetworkDoesNotOfferConnect(t *testing.T) {
	now := time.Now()
	mode := "host"
	item := domain.Component{Kind: "tcp", ContainerNetworkMode: &mode, Capabilities: []domain.ComponentCapability{{Type: "tcp", Status: "AVAILABLE"}}, Placements: []domain.ComponentPlacement{{NodeLastSeenAt: &now, EndpointType: "docker", Status: "RUNNING"}}}
	api := &API{offlineThreshold: time.Minute}
	api.presentResource(&item)
	if len(item.AvailableActions) != 0 {
		t.Fatalf("host network advertised as connectable: %+v", item.AvailableActions)
	}
}

func TestPresentResourceBuildsSSHIdentityFromNode(t *testing.T) {
	now := time.Now()
	api := &API{offlineThreshold: 90 * time.Second}
	resource := domain.Component{
		Name: "SSH", Kind: "ssh", Status: "UNKNOWN",
		Capabilities: []domain.ComponentCapability{{Type: "ssh", Status: "AVAILABLE"}},
		Placements:   []domain.ComponentPlacement{{NodeName: "node-a", NodeLastSeenAt: &now, Status: "UNKNOWN"}},
	}

	api.presentResource(&resource)

	if resource.DisplayName != "node-a" || resource.LocationSummary != "node-a" || resource.DisplayStatus != "ONLINE" {
		t.Fatalf("unexpected SSH presentation: %#v", resource)
	}
	if len(resource.AvailableActions) != 1 || resource.AvailableActions[0] != "ssh" {
		t.Fatalf("available actions = %#v", resource.AvailableActions)
	}
}

func TestPresentResourceMarksStalePostgresRuntimeUnreachable(t *testing.T) {
	old := time.Now().Add(-10 * time.Minute)
	api := &API{offlineThreshold: 90 * time.Second}
	resource := domain.Component{
		Name: "postgres", Kind: "postgres", Status: "RUNNING",
		Placements: []domain.ComponentPlacement{{
			NodeName: "node-a", NodeLastSeenAt: &old,
			EndpointHost: "sample-postgresql-postgres-1",
		}},
	}

	api.presentResource(&resource)

	if resource.DisplayName != "sample-postgresql-postgres-1" {
		t.Fatalf("display name = %q", resource.DisplayName)
	}
	if resource.LocationSummary != "node-a / sample-postgresql-postgres-1" {
		t.Fatalf("location = %q", resource.LocationSummary)
	}
	if resource.DisplayStatus != "UNREACHABLE" {
		t.Fatalf("display status = %q", resource.DisplayStatus)
	}
}

func TestPresentResourceKeepsExplicitStoppedPostgresStatus(t *testing.T) {
	old := time.Now().Add(-10 * time.Minute)
	api := &API{offlineThreshold: 90 * time.Second}
	resource := domain.Component{
		Name: "postgres", Kind: "postgres", Status: "STOPPED",
		Placements: []domain.ComponentPlacement{{
			NodeName: "node-a", NodeLastSeenAt: &old, Status: "STOPPED",
		}},
	}

	api.presentResource(&resource)

	if resource.DisplayStatus != "STOPPED" {
		t.Fatalf("display status = %q", resource.DisplayStatus)
	}
}

func TestPresentResourcePreservesUserNameAndReportsOfflineSSH(t *testing.T) {
	old := time.Now().Add(-10 * time.Minute)
	api := &API{offlineThreshold: 90 * time.Second}
	resource := domain.Component{
		Name: "示例服务器", Kind: "ssh", Status: "UNKNOWN",
		Placements: []domain.ComponentPlacement{{NodeName: "node-a", NodeLastSeenAt: &old}},
	}

	api.presentResource(&resource)

	if resource.DisplayName != "示例服务器" || resource.DisplayStatus != "OFFLINE" {
		t.Fatalf("unexpected renamed SSH presentation: %#v", resource)
	}
}

func TestBusinessHealthUsesEffectiveResourcePresentation(t *testing.T) {
	if got := businessHealth(nil); got != "EMPTY" {
		t.Fatalf("empty business health = %q", got)
	}
	if got := businessHealth([]domain.Component{{DisplayStatus: "ONLINE"}, {DisplayStatus: "RUNNING"}}); got != "HEALTHY" {
		t.Fatalf("healthy business health = %q", got)
	}
	if got := businessHealth([]domain.Component{{DisplayStatus: "ONLINE"}, {DisplayStatus: "UNREACHABLE"}}); got != "ATTENTION" {
		t.Fatalf("attention business health = %q", got)
	}
}

func TestVersionEndpointReportsBuildIdentityWithoutAuthentication(t *testing.T) {
	api := New(newMemoryStore(), slog.New(slog.NewTextHandler(io.Discard, nil)), "admin", "unused", time.Hour, false)
	api.SetBuildInfo("0.1.0", "0123456789abcdef", "2026-09-23T10:00:00Z")
	response := newTestClient(api.Handler()).call(t, http.MethodGet, "/api/v1/version", nil, "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("version status = %d", response.StatusCode)
	}
	var got map[string]string
	decode(t, response, &got)
	if got["version"] != "0.1.0" || got["git_commit"] != "0123456789abcdef" || got["build_time"] != "2026-09-23T10:00:00Z" {
		t.Fatalf("unexpected build identity: %#v", got)
	}
}

func TestVersionEndpointUsesExplicitDevelopmentFallbacks(t *testing.T) {
	api := New(newMemoryStore(), slog.New(slog.NewTextHandler(io.Discard, nil)), "admin", "unused", time.Hour, false)
	api.SetBuildInfo("", "", "")
	response := newTestClient(api.Handler()).call(t, http.MethodGet, "/api/v1/version", nil, "")
	var got map[string]string
	decode(t, response, &got)
	if got["version"] != "dev" || got["git_commit"] != "unknown" || got["build_time"] != "unknown" {
		t.Fatalf("unexpected development identity: %#v", got)
	}
}

func TestParseCapabilitySelectorSupportsDirectAndBusinessResources(t *testing.T) {
	for _, valid := range []string{"server:ssh", "production-db:postgres", "orders/api:ssh", "orders/production-db:postgres"} {
		business, component, capability, ok := parseCapabilitySelector(valid)
		if !ok || component == "" || capability == "" {
			t.Fatalf("valid selector %q parsed as %q %q %q %t", valid, business, component, capability, ok)
		}
	}
	for _, invalid := range []string{"127.0.0.1:22", "orders/db", "orders/db:redis", "orders/db:postgres:5432", "/db:postgres"} {
		if _, _, _, ok := parseCapabilitySelector(invalid); ok {
			t.Fatalf("unsafe or legacy selector %q was accepted", invalid)
		}
	}
}

func TestCandidateInboxClassificationAndIgnoreAPI(t *testing.T) {
	hash, _ := bcrypt.GenerateFromPassword([]byte("candidate-api-password"), bcrypt.MinCost)
	fake := newMemoryStore()
	fake.businesses["business-a"] = domain.Business{ID: "business-a", Slug: "node-deck", Name: "Noderivo"}
	fake.businesses["business-b"] = domain.Business{ID: "business-b", Slug: "example-app", Name: "ExampleApp"}
	fake.candidates["candidate-1"] = domain.ServiceCandidate{ID: "candidate-1", NodeID: "node-1", NodeName: "node-b", SuggestedName: "postgres", Type: "postgres", State: "PENDING", RuntimeType: "docker", Status: "RUNNING"}
	fake.candidates["candidate-2"] = domain.ServiceCandidate{ID: "candidate-2", NodeID: "node-1", NodeName: "node-b", SuggestedName: "postgres", Type: "postgres", State: "PENDING", RuntimeType: "docker", Status: "RUNNING"}
	fake.candidates["candidate-3"] = domain.ServiceCandidate{ID: "candidate-3", NodeID: "node-1", NodeName: "node-b", SuggestedName: "standalone-postgres", Type: "postgres", State: "PENDING", RuntimeType: "docker", Status: "RUNNING"}
	client := newTestClient(newMemoryAPI(fake, slog.New(slog.NewTextHandler(io.Discard, nil)), "admin", string(hash), time.Hour, false).Handler())
	response := client.call(t, http.MethodPost, "/api/v1/auth/login", map[string]string{"username": "admin", "password": "candidate-api-password"}, "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("login status=%d", response.StatusCode)
	}
	response.Body.Close()
	csrf := client.cookie(t, csrfCookie)

	response = client.call(t, http.MethodGet, "/api/v1/service-candidates?state=PENDING", nil, "")
	var inbox struct {
		Items []domain.ServiceCandidate `json:"items"`
	}
	decode(t, response, &inbox)
	if response.StatusCode != http.StatusOK || len(inbox.Items) != 3 {
		t.Fatalf("candidate inbox status=%d items=%#v", response.StatusCode, inbox.Items)
	}
	response = client.call(t, http.MethodGet, "/api/v1/service-candidates/candidate-1", nil, "")
	var detail domain.ServiceCandidate
	decode(t, response, &detail)
	if response.StatusCode != http.StatusOK || detail.ID != "candidate-1" {
		t.Fatalf("candidate detail status=%d detail=%#v", response.StatusCode, detail)
	}

	input := domain.CandidateClassificationInput{Mode: "new", Name: "production-db", Slug: "production-db", Kind: "postgres", BusinessIDs: []string{"business-a", "business-b"}}
	response = client.call(t, http.MethodPost, "/api/v1/service-candidates/candidate-1/classify", input, csrf)
	var component domain.Component
	decode(t, response, &component)
	if response.StatusCode != http.StatusCreated || component.Name != "production-db" {
		t.Fatalf("classification status=%d component=%#v", response.StatusCode, component)
	}
	response = client.call(t, http.MethodPost, "/api/v1/service-candidates/candidate-1/classify", input, csrf)
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("repeated classification status=%d", response.StatusCode)
	}
	response.Body.Close()
	response = client.call(t, http.MethodPost, "/api/v1/service-candidates/candidate-2/ignore", nil, csrf)
	var ignored domain.ServiceCandidate
	decode(t, response, &ignored)
	if response.StatusCode != http.StatusOK || ignored.State != "IGNORED" {
		t.Fatalf("ignore status=%d candidate=%#v", response.StatusCode, ignored)
	}
	standaloneInput := domain.CandidateClassificationInput{Mode: "new", Name: "standalone-db", Slug: "standalone-db", Kind: "postgres"}
	response = client.call(t, http.MethodPost, "/api/v1/service-candidates/candidate-3/classify", standaloneInput, csrf)
	decode(t, response, &component)
	if response.StatusCode != http.StatusCreated || component.Name != "standalone-db" || len(fake.serviceLinks[component.ID]) != 0 {
		t.Fatalf("standalone classification status=%d component=%#v links=%#v", response.StatusCode, component, fake.serviceLinks[component.ID])
	}
	response = client.call(t, http.MethodGet, "/api/v1/service-candidates?state=PENDING", nil, "")
	decode(t, response, &inbox)
	if len(inbox.Items) != 0 {
		t.Fatalf("finalized candidates remain pending: %#v", inbox.Items)
	}
}

func TestAccountManagementAndImmediateRevocation(t *testing.T) {
	hash, _ := bcrypt.GenerateFromPassword([]byte("admin-password"), bcrypt.MinCost)
	fake := newMemoryStore()
	handler := newMemoryAPI(fake, slog.New(slog.NewTextHandler(io.Discard, nil)), "admin", string(hash), time.Hour, false).Handler()
	admin := newTestClient(handler)
	response := admin.call(t, http.MethodPost, "/api/v1/auth/login", map[string]string{"username": "admin", "password": "admin-password"}, "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("admin login: %d", response.StatusCode)
	}
	response.Body.Close()
	adminCSRF := admin.cookie(t, csrfCookie)
	response = admin.call(t, http.MethodPost, "/api/v1/admin/users", map[string]string{"username": "亚娟", "email": "yajuan@example.com", "password": "initial-password"}, adminCSRF)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("create user: %d", response.StatusCode)
	}
	var created domain.User
	decode(t, response, &created)
	if created.Role != "user" || created.WorkspaceID == "" || created.Email != "yajuan@example.com" {
		t.Fatalf("created user: %+v", created)
	}
	response = admin.call(t, http.MethodPatch, "/api/v1/admin/users/"+created.ID+"/email", map[string]string{"email": "updated@example.com"}, adminCSRF)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("update user email: %d", response.StatusCode)
	}
	decode(t, response, &created)
	if created.Email != "updated@example.com" {
		t.Fatalf("updated email: %+v", created)
	}
	user := newTestClient(handler)
	response = user.call(t, http.MethodPost, "/api/v1/auth/login", map[string]string{"username": "亚娟", "password": "initial-password"}, "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("user login: %d", response.StatusCode)
	}
	response.Body.Close()
	userCSRF := user.cookie(t, csrfCookie)
	response = user.call(t, http.MethodGet, "/api/v1/auth/me", nil, "")
	var identity domain.User
	decode(t, response, &identity)
	if identity.ID != created.ID || identity.Role != "user" {
		t.Fatalf("user identity: %+v", identity)
	}
	for _, endpoint := range []struct{ method, path string }{{"GET", "/api/v1/admin/mail"}, {"POST", "/api/v1/admin/mail/draft"}, {"POST", "/api/v1/admin/mail/test"}, {"POST", "/api/v1/admin/mail/activate"}, {"POST", "/api/v1/admin/mail/signup"}} {
		denied := user.call(t, endpoint.method, endpoint.path, nil, userCSRF)
		denied.Body.Close()
		if denied.StatusCode != 403 {
			t.Fatalf("ordinary user reached %s: %d", endpoint.path, denied.StatusCode)
		}
	}
	response = user.call(t, http.MethodGet, "/api/v1/admin/users", nil, "")
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("user accessed account management: %d", response.StatusCode)
	}
	response.Body.Close()
	response = user.call(t, http.MethodPatch, "/api/v1/admin/users/"+created.ID+"/email", map[string]string{"email": "stolen@example.com"}, userCSRF)
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("user updated account email: %d", response.StatusCode)
	}
	response.Body.Close()
	response = admin.call(t, http.MethodPatch, "/api/v1/admin/users/"+created.ID+"/status", map[string]string{"status": "disabled"}, adminCSRF)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("disable user: %d", response.StatusCode)
	}
	response.Body.Close()
	response = user.call(t, http.MethodGet, "/api/v1/auth/me", nil, "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("disabled Session accepted: %d", response.StatusCode)
	}
	response.Body.Close()
	response = user.call(t, http.MethodPost, "/api/v1/cli/login", map[string]string{"username": "亚娟", "password": "initial-password"}, "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("disabled CLI login accepted: %d", response.StatusCode)
	}
	response.Body.Close()
	response = admin.call(t, http.MethodPatch, "/api/v1/admin/users/"+created.ID+"/status", map[string]string{"status": "active"}, adminCSRF)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("enable user: %d", response.StatusCode)
	}
	response.Body.Close()
	response = user.call(t, http.MethodPost, "/api/v1/auth/login", map[string]string{"username": "亚娟", "password": "initial-password"}, "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("user relogin: %d", response.StatusCode)
	}
	response.Body.Close()
	userCSRF = user.cookie(t, csrfCookie)
	response = user.call(t, http.MethodPost, "/api/v1/auth/password", map[string]string{"current_password": "initial-password", "new_password": "replacement-password"}, userCSRF)
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("change password: %d", response.StatusCode)
	}
	response.Body.Close()
	response = user.call(t, http.MethodGet, "/api/v1/auth/me", nil, "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("old Session survived password change: %d", response.StatusCode)
	}
	response.Body.Close()
	response = user.call(t, http.MethodPost, "/api/v1/auth/login", map[string]string{"username": "亚娟", "password": "replacement-password"}, "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("new password rejected: %d", response.StatusCode)
	}
	response.Body.Close()
	response = admin.call(t, http.MethodPatch, "/api/v1/admin/users/admin-user/status", map[string]string{"status": "disabled"}, adminCSRF)
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("sole admin disabled: %d", response.StatusCode)
	}
	response.Body.Close()
}

func TestAuthenticationNodeCRUDAndTokenLifecycle(t *testing.T) {
	hash, err := bcrypt.GenerateFromPassword([]byte("correct horse battery staple"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	fake := newMemoryStore()
	api := newMemoryAPI(fake, slog.New(slog.NewTextHandler(io.Discard, nil)), "admin", string(hash), time.Hour, false)
	client := newTestClient(api.Handler())

	response := client.call(t, http.MethodGet, "/api/v1/nodes", nil, "")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", response.StatusCode)
	}
	response.Body.Close()

	response = client.call(t, http.MethodPost, "/api/v1/auth/login", map[string]string{"username": "admin", "password": "correct horse battery staple"}, "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d", response.StatusCode)
	}
	response.Body.Close()
	csrf := client.cookie(t, csrfCookie)

	input := domain.NodeInput{Name: "tokyo-01", IPAddress: stringPtr("203.0.113.10"), Provider: stringPtr("Example Cloud"), Region: stringPtr("Tokyo"), SSHHostAlias: stringPtr("tokyo-1")}
	response = client.call(t, http.MethodPost, "/api/v1/nodes", input, "")
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("missing csrf status = %d", response.StatusCode)
	}
	response.Body.Close()

	currentWorkspace := client.workspace
	for expected, want := range map[string]int{"": 428, "old-workspace": 409} {
		client.workspace = expected
		stale := client.call(t, http.MethodPost, "/api/v1/nodes", input, csrf)
		stale.Body.Close()
		if stale.StatusCode != want || len(fake.nodes) != 0 {
			t.Fatalf("workspace binding: status=%d nodes=%d", stale.StatusCode, len(fake.nodes))
		}
	}
	client.workspace = currentWorkspace
	response = client.call(t, http.MethodPost, "/api/v1/nodes", input, csrf)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("create status = %d", response.StatusCode)
	}
	var created domain.Node
	decode(t, response, &created)
	if created.Status != "UNKNOWN" || created.Name != input.Name {
		t.Fatalf("unexpected created node: %#v", created)
	}

	response = client.call(t, http.MethodGet, "/api/v1/nodes", nil, "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("list status = %d", response.StatusCode)
	}
	var list struct {
		Items []domain.Node `json:"items"`
	}
	decode(t, response, &list)
	if len(list.Items) != 1 {
		t.Fatalf("node count = %d", len(list.Items))
	}

	response = client.call(t, http.MethodPost, "/api/v1/nodes/"+created.ID+"/token", nil, csrf)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("issue token status = %d", response.StatusCode)
	}
	var token struct {
		Token string `json:"token"`
	}
	decode(t, response, &token)
	if len(token.Token) < 40 || fake.tokenHash == token.Token {
		t.Fatal("token missing or stored in plaintext")
	}

	input.Name = "tokyo-core-01"
	response = client.call(t, http.MethodPatch, "/api/v1/nodes/"+created.ID, input, csrf)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("update status = %d", response.StatusCode)
	}
	response.Body.Close()

	response = client.call(t, http.MethodDelete, "/api/v1/nodes/"+created.ID+"/token", nil, csrf)
	if response.StatusCode != http.StatusNoContent || fake.tokenHash != "" {
		t.Fatalf("revoke status = %d", response.StatusCode)
	}
	response.Body.Close()

	response = client.call(t, http.MethodDelete, "/api/v1/nodes/"+created.ID+"?confirm_protected=true", nil, csrf)
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("delete status = %d", response.StatusCode)
	}
	response.Body.Close()
}

func TestAgentAuthenticationHeartbeatAndReport(t *testing.T) {
	hash, _ := bcrypt.GenerateFromPassword([]byte("correct horse battery staple"), bcrypt.MinCost)
	fake := newMemoryStore()
	token := "this-is-a-valid-node-token-with-enough-entropy"
	fake.tokenHash = digest(token)
	client := newTestClient(newMemoryAPI(fake, slog.New(slog.NewTextHandler(io.Discard, nil)), "admin", string(hash), time.Hour, false).Handler())

	heartbeat := protocol.Heartbeat{ProtocolVersion: protocol.Version, AgentVersion: "test", SentAt: time.Now().UTC()}
	response := client.agentCall(t, http.MethodPost, "/api/v1/agent/heartbeat", heartbeat, token)
	if response.StatusCode != http.StatusNoContent || fake.lastSeen.IsZero() {
		t.Fatalf("heartbeat status=%d lastSeen=%v", response.StatusCode, fake.lastSeen)
	}
	response.Body.Close()

	report := protocol.Report{ProtocolVersion: protocol.Version, ReportID: "report-id-with-sufficient-length", AgentVersion: "test", SampledAt: time.Now().UTC(), System: protocol.SystemModule{ModuleState: protocol.ModuleState{Success: true, Complete: true}, Data: &protocol.SystemInfo{Hostname: "node", OS: "Linux", Architecture: "amd64", CPUCores: 2, MemoryTotal: 1024}}}
	response = client.agentCall(t, http.MethodPost, "/api/v1/agent/report", report, token)
	if response.StatusCode != http.StatusOK || fake.report.ReportID != report.ReportID {
		t.Fatalf("report status=%d stored=%q", response.StatusCode, fake.report.ReportID)
	}
	response.Body.Close()

	response = client.agentCall(t, http.MethodPost, "/api/v1/agent/heartbeat", heartbeat, "wrong-token-with-sufficient-length-000000")
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("invalid token status=%d", response.StatusCode)
	}
	response.Body.Close()
}

func TestControllerObservedAddressAndInventoryValidation(t *testing.T) {
	resolver := newClientIPResolver([]netip.Prefix{netip.MustParsePrefix("172.18.0.0/16")})
	request := httptest.NewRequest(http.MethodGet, "http://controller/api/v1/agent/control", nil)
	request.RemoteAddr = "172.18.0.4:43122"
	request.Header.Set("X-Forwarded-For", "203.0.113.42")
	if got := resolver.Resolve(request); got != "203.0.113.42" {
		t.Fatalf("client IP = %q", got)
	}
	request.RemoteAddr = "203.0.113.10:43122"
	if got := resolver.Resolve(request); got != "203.0.113.10" {
		t.Fatalf("public direct source trusted forwarded header: %q", got)
	}
	address := protocol.NetworkAddress{Address: "10.0.1.8", Prefix: 24, Family: "ipv4"}
	inventory := protocol.Inventory{Hostname: "host-a", OS: "Linux", Architecture: "amd64", CPUCores: 2, MemoryTotal: 1024, Interfaces: []protocol.NetworkInterface{{Name: "eth0", State: "up", DefaultRoute: true, Addresses: []protocol.NetworkAddress{address}}}, PrimaryLocalAddress: &address}
	if !validInventory(inventory) {
		t.Fatal("valid inventory was rejected")
	}
	badPrimary := protocol.NetworkAddress{Address: "10.0.1.9", Prefix: 24, Family: "ipv4"}
	inventory.PrimaryLocalAddress = &badPrimary
	if validInventory(inventory) {
		t.Fatal("primary address absent from interfaces was accepted")
	}
}

func TestReverseTunnelControlSessionAndBinaryRelay(t *testing.T) {
	hash, _ := bcrypt.GenerateFromPassword([]byte("correct horse battery staple"), bcrypt.MinCost)
	fake := newMemoryStore()
	agentToken := "this-is-a-valid-node-token-with-enough-entropy"
	fake.tokenHash = digest(agentToken)
	containerID := strings.Repeat("a", 64)
	fake.nodes["node-1"] = domain.Node{ID: "node-1", Name: "qa-jump"}
	fake.services["service-1"] = domain.Service{ID: "service-1", NodeID: "node-1", NodeName: "qa-jump", Name: "postgres", Type: "postgres", RuntimeType: "docker", RuntimeRef: &containerID, EndpointType: "docker", EndpointHost: "postgres", EndpointPort: 5432, InternalPort: intPtr(5432)}
	server := httptest.NewServer(newMemoryAPI(fake, slog.New(slog.NewTextHandler(io.Discard, nil)), "admin", string(hash), time.Hour, false).Handler())
	defer server.Close()

	wsBase := "ws" + strings.TrimPrefix(server.URL, "http")
	agentHeader := http.Header{"Authorization": []string{"Bearer " + agentToken}}
	control, _, err := websocket.Dial(context.Background(), wsBase+"/api/v1/agent/control", &websocket.DialOptions{HTTPHeader: agentHeader})
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close(websocket.StatusNormalClosure, "test complete")
	if err := wsjson.Write(context.Background(), control, protocol.ControlMessage{Type: protocol.ControlHeartbeat, ProtocolVersion: protocol.Version, AgentVersion: "test", SentAt: time.Now()}); err != nil {
		t.Fatal(err)
	}

	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": "correct horse battery staple", "name": "test-cli"})
	loginResponse, err := server.Client().Post(server.URL+"/api/v1/cli/login", "application/json", bytes.NewReader(loginBody))
	if err != nil {
		t.Fatal(err)
	}
	var login struct {
		Token string `json:"token"`
	}
	decode(t, loginResponse, &login)

	createBody, _ := json.Marshal(map[string]any{"service_id": "service-1", "local_port": 54321, "client_version": "test"})
	request, _ := http.NewRequest(http.MethodPost, server.URL+"/api/tunnel-sessions", bytes.NewReader(createBody))
	request.Header.Set("Authorization", "Bearer "+login.Token)
	request.Header.Set("Content-Type", "application/json")
	createResponse, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if createResponse.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(createResponse.Body)
		t.Fatalf("create session status=%d body=%s", createResponse.StatusCode, body)
	}
	var created struct {
		SessionID string `json:"session_id"`
		RelayURL  string `json:"relay_url"`
		Ticket    string `json:"ticket"`
	}
	decode(t, createResponse, &created)
	var command protocol.ControlMessage
	if err := wsjson.Read(context.Background(), control, &command); err != nil {
		t.Fatal(err)
	}
	if command.Type != protocol.ControlOpenTunnel || command.Endpoint == nil || command.Endpoint.Type != "docker" || command.Endpoint.ContainerID != containerID {
		t.Fatalf("unexpected control command: %+v", command)
	}

	dialRelay := func(ticket string) (*websocket.Conn, net.Conn) {
		t.Helper()
		relayURL, _ := url.Parse(wsBase + created.RelayURL)
		query := relayURL.Query()
		query.Set("session_id", created.SessionID)
		relayURL.RawQuery = query.Encode()
		header := http.Header{"Authorization": []string{"Bearer " + ticket}}
		connection, _, dialErr := websocket.Dial(context.Background(), relayURL.String(), &websocket.DialOptions{HTTPHeader: header})
		if dialErr != nil {
			t.Fatal(dialErr)
		}
		return connection, websocket.NetConn(context.Background(), connection, websocket.MessageBinary)
	}
	agentWS, agentStream := dialRelay(command.Ticket)
	defer agentWS.Close(websocket.StatusNormalClosure, "test complete")
	cliWS, cliStream := dialRelay(created.Ticket)
	defer cliWS.Close(websocket.StatusNormalClosure, "test complete")

	go func() { _, _ = cliStream.Write([]byte("request")) }()
	requestBytes := make([]byte, 7)
	if _, err := io.ReadFull(agentStream, requestBytes); err != nil || string(requestBytes) != "request" {
		t.Fatalf("agent received %q, %v", requestBytes, err)
	}
	go func() { _, _ = agentStream.Write([]byte("response")) }()
	responseBytes := make([]byte, 8)
	if _, err := io.ReadFull(cliStream, responseBytes); err != nil || string(responseBytes) != "response" {
		t.Fatalf("CLI received %q, %v", responseBytes, err)
	}
	_ = cliStream.Close()
}

func TestSSHServiceTunnelSessionUsesServerOwnedEndpoint(t *testing.T) {
	hash, _ := bcrypt.GenerateFromPassword([]byte("correct horse battery staple"), bcrypt.MinCost)
	fake := newMemoryStore()
	agentToken := "this-is-a-valid-node-token-with-enough-entropy"
	fake.tokenHash = digest(agentToken)
	fake.nodes["node-1"] = domain.Node{ID: "node-1", Name: "ssh-node"}
	// A deliberately corrupt persisted endpoint demonstrates that the tunnel
	// command derives the SSH target from the service type, not client data.
	fake.services["ssh-service"] = domain.Service{ID: "ssh-service", NodeID: "node-1", NodeName: "ssh-node", Name: "SSH", Type: domain.ServiceTypeSSH, RuntimeType: "systemd", EndpointType: "host", EndpointHost: "10.0.0.8", EndpointPort: 2222, Source: domain.SSHServiceSource}
	server := httptest.NewServer(newMemoryAPI(fake, slog.New(slog.NewTextHandler(io.Discard, nil)), "admin", string(hash), time.Hour, false).Handler())
	defer server.Close()

	wsBase := "ws" + strings.TrimPrefix(server.URL, "http")
	control, _, err := websocket.Dial(context.Background(), wsBase+"/api/v1/agent/control", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + agentToken}}})
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close(websocket.StatusNormalClosure, "test complete")

	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": "correct horse battery staple", "name": "test-cli"})
	loginResponse, err := server.Client().Post(server.URL+"/api/v1/cli/login", "application/json", bytes.NewReader(loginBody))
	if err != nil {
		t.Fatal(err)
	}
	var login struct {
		Token string `json:"token"`
	}
	decode(t, loginResponse, &login)

	createBody, _ := json.Marshal(map[string]any{"service_id": "ssh-service", "local_port": 2222, "client_version": "test"})
	request, _ := http.NewRequest(http.MethodPost, server.URL+"/api/v1/tunnel-sessions", bytes.NewReader(createBody))
	request.Header.Set("Authorization", "Bearer "+login.Token)
	request.Header.Set("Content-Type", "application/json")
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("create SSH session status=%d body=%s", response.StatusCode, body)
	}
	response.Body.Close()

	var command protocol.ControlMessage
	if err := wsjson.Read(context.Background(), control, &command); err != nil {
		t.Fatal(err)
	}
	if command.Type != protocol.ControlOpenTunnel || command.Endpoint == nil || command.Endpoint.Type != "tcp" || command.Endpoint.Host != domain.SSHServiceHost || command.Endpoint.Port != domain.SSHServicePort {
		t.Fatalf("unexpected SSH tunnel command: %+v", command)
	}
	if fake.auditInput.TargetHost != domain.SSHServiceHost || fake.auditInput.TargetPort != domain.SSHServicePort || fake.auditInput.Transport != "relay" {
		t.Fatalf("unexpected SSH tunnel audit: %+v", fake.auditInput)
	}
}

func TestAgentUpgradeAPIUsesOnlineControlConnection(t *testing.T) {
	hash, _ := bcrypt.GenerateFromPassword([]byte("correct horse battery staple"), bcrypt.MinCost)
	fake := newMemoryStore()
	architecture := "amd64"
	oldVersion := "0.1.0+old"
	fake.nodes["node-1"] = domain.Node{ID: "node-1", Name: "japan", Architecture: &architecture, AgentVersion: &oldVersion}
	apiServer := newMemoryAPI(fake, slog.New(slog.NewTextHandler(io.Discard, nil)), "admin", string(hash), time.Hour, false)
	apiServer.SetAgentReleaseVersion("0.1.0+new")
	commands := make(chan protocol.ControlMessage, 1)
	unregister := apiServer.tunnels.RegisterAgent("node-1", func(message protocol.ControlMessage) error { commands <- message; return nil }, func() {})
	defer unregister()
	client := newTestClient(apiServer.Handler())
	response := client.call(t, http.MethodPost, "/api/v1/auth/login", map[string]string{"username": "admin", "password": "correct horse battery staple"}, "")
	response.Body.Close()
	node := fake.nodes["node-1"]
	mac := "macOS"
	node.OS = &mac
	fake.nodes["node-1"] = node
	apiServer.setNodeStatus(&node)
	if node.AgentUpgradeAvailable {
		t.Fatal("Intel Mac advertised a Linux upgrade")
	}
	response = client.call(t, http.MethodPost, "/api/v1/nodes/node-1/agent-upgrade", nil, client.cookie(t, csrfCookie))
	response.Body.Close()
	if response.StatusCode != http.StatusUnprocessableEntity || len(commands) != 0 {
		t.Fatal("upgrade sent to Intel Mac")
	}
	node.OS = nil
	fake.nodes["node-1"] = node
	response = client.call(t, http.MethodPost, "/api/v1/nodes/node-1/agent-upgrade", nil, client.cookie(t, csrfCookie))
	if response.StatusCode != http.StatusAccepted {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("upgrade status=%d body=%s", response.StatusCode, body)
	}
	response.Body.Close()
	command := <-commands
	if command.Type != protocol.ControlUpgradeAgent || command.TargetVersion != "0.1.0+new" || fake.upgradeStatus != "REQUESTED" {
		t.Fatalf("command=%+v status=%s", command, fake.upgradeStatus)
	}
}

func TestRefreshNodeReportRequiresOnlineAgentAndWaitsForReport(t *testing.T) {
	hash, _ := bcrypt.GenerateFromPassword([]byte("correct horse battery staple"), bcrypt.MinCost)
	fake := newMemoryStore()
	fake.nodes["node-1"] = domain.Node{ID: "node-1", Name: "tokyo"}
	apiServer := newMemoryAPI(fake, slog.New(slog.NewTextHandler(io.Discard, nil)), "admin", string(hash), time.Hour, false)
	client := newTestClient(apiServer.Handler())
	login := client.call(t, http.MethodPost, "/api/v1/auth/login", map[string]string{"username": "admin", "password": "correct horse battery staple"}, "")
	login.Body.Close()
	path := "/api/v1/nodes/node-1/refresh-report"
	response := client.call(t, http.MethodPost, path, nil, client.cookie(t, csrfCookie))
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("offline refresh status=%d", response.StatusCode)
	}
	response.Body.Close()

	commands := make(chan protocol.ControlMessage, 1)
	unregister := apiServer.tunnels.RegisterAgent("node-1", func(message protocol.ControlMessage) error { commands <- message; return nil }, func() {})
	defer unregister()
	responses := make(chan *http.Response, 1)
	go func() { responses <- client.call(t, http.MethodPost, path, nil, client.cookie(t, csrfCookie)) }()
	command := <-commands
	if command.Type != protocol.ControlRefreshReport || command.RequestID == "" {
		t.Fatalf("unexpected command: %+v", command)
	}
	response = client.call(t, http.MethodPost, path, nil, client.cookie(t, csrfCookie))
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate refresh status=%d", response.StatusCode)
	}
	response.Body.Close()
	sampledAt := time.Now().UTC().Truncate(time.Second)
	apiServer.tunnels.ResolveRequest(protocol.ControlMessage{Type: protocol.ControlRefreshResult, RequestID: command.RequestID, SentAt: sampledAt})
	response = <-responses
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("completed refresh status=%d body=%s", response.StatusCode, body)
	}
	var result struct {
		SampledAt time.Time `json:"sampled_at"`
	}
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil || !result.SampledAt.Equal(sampledAt) {
		t.Fatalf("sampled_at=%s decode=%v", result.SampledAt, err)
	}
}

func TestCLIAuthConnectAndTunnelAudit(t *testing.T) {
	hash, _ := bcrypt.GenerateFromPassword([]byte("correct horse battery staple"), bcrypt.MinCost)
	fake := newMemoryStore()
	fake.nodes["node-1"] = domain.Node{ID: "node-1", Name: "tokyo-1", SSHHostAlias: stringPtr("tokyo-1")}
	fake.services["service-1"] = domain.Service{ID: "service-1", NodeID: "node-1", NodeName: "tokyo-1", Name: "pg-main", Type: "postgres", RuntimeType: "docker", EndpointType: "host", EndpointHost: "127.0.0.1", EndpointPort: 15432}
	client := newTestClient(newMemoryAPI(fake, slog.New(slog.NewTextHandler(io.Discard, nil)), "admin", string(hash), time.Hour, false).Handler())

	response := client.call(t, http.MethodPost, "/api/v1/cli/login", map[string]string{"username": "admin", "password": "correct horse battery staple", "name": "miaos-mac"}, "")
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("CLI login status=%d", response.StatusCode)
	}
	var login struct {
		Token string `json:"token"`
	}
	decode(t, response, &login)
	if len(login.Token) < 32 {
		t.Fatal("CLI token missing")
	}
	if _, plaintextStored := fake.cliTokens[login.Token]; plaintextStored {
		t.Fatal("CLI token stored in plaintext")
	}

	response = client.bearerCall(t, http.MethodGet, "/api/v1/cli/whoami", nil, login.Token)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("whoami status=%d", response.StatusCode)
	}
	response.Body.Close()

	audit := domain.TunnelAuditInput{ServiceID: "service-1", Transport: "ssh", LocalHost: "127.0.0.1", LocalPort: 15432, TargetHost: "127.0.0.1", TargetPort: 15432, ClientVersion: "test"}
	response = client.bearerCall(t, http.MethodPost, "/api/v1/cli/tunnels", audit, login.Token)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("create tunnel audit status=%d", response.StatusCode)
	}
	var created struct {
		ID string `json:"id"`
	}
	decode(t, response, &created)
	response = client.bearerCall(t, http.MethodPatch, "/api/v1/cli/tunnels/"+created.ID, map[string]string{"status": "CONNECTING"}, login.Token)
	if response.StatusCode != http.StatusNoContent || fake.auditStatus != "CONNECTING" {
		t.Fatalf("audit update status=%d lifecycle=%s", response.StatusCode, fake.auditStatus)
	}
	response.Body.Close()
	response = client.bearerCall(t, http.MethodPatch, "/api/v1/cli/tunnels/"+created.ID, map[string]string{"status": "LOST"}, login.Token)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("terminal audit without result status=%d", response.StatusCode)
	}
	response.Body.Close()

	audit.TargetPort = 5432
	response = client.bearerCall(t, http.MethodPost, "/api/v1/cli/tunnels", audit, login.Token)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("mismatched endpoint status=%d", response.StatusCode)
	}
	response.Body.Close()

	response = client.bearerCall(t, http.MethodDelete, "/api/v1/cli/token", nil, login.Token)
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("CLI logout status=%d", response.StatusCode)
	}
	response.Body.Close()
	response = client.bearerCall(t, http.MethodGet, "/api/v1/cli/whoami", nil, login.Token)
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("revoked CLI token status=%d", response.StatusCode)
	}
	response.Body.Close()
}

func TestDockerReportValidationAndContainerAPIs(t *testing.T) {
	hash, _ := bcrypt.GenerateFromPassword([]byte("correct horse battery staple"), bcrypt.MinCost)
	fake := newMemoryStore()
	token := "this-is-a-valid-node-token-with-enough-entropy"
	fake.tokenHash = digest(token)
	fake.containers = []domain.Container{{ID: "workload-1", NodeID: "node-1", NodeName: "Tokyo", ContainerID: "1234567890abcdef", Name: "web", Image: "nginx:latest", State: "running", Status: "Up", LastSeenAt: time.Now()}}
	fake.projects = []domain.ComposeProject{{ID: "project-1", NodeID: "node-1", Name: "site", ContainerCount: 1, RunningCount: 1, Status: "RUNNING"}}
	fake.overview = domain.Overview{Nodes: 1, OnlineNodes: 1, Containers: 1, RunningContainers: 1}
	fake.problems = []domain.Problem{{ID: "problem-1", Type: "CONTAINER_UNHEALTHY", Severity: "WARNING", NodeID: "node-1", NodeName: "Tokyo", Confirmed: true}}
	client := newTestClient(newMemoryAPI(fake, slog.New(slog.NewTextHandler(io.Discard, nil)), "admin", string(hash), time.Hour, false).Handler())

	response := client.call(t, http.MethodPost, "/api/v1/auth/login", map[string]string{"username": "admin", "password": "correct horse battery staple"}, "")
	response.Body.Close()
	for _, path := range []string{"/api/v1/overview", "/api/v1/problems", "/api/v1/nodes/node-1/containers", "/api/v1/nodes/node-1/workloads", "/api/v1/containers/workload-1"} {
		response = client.call(t, http.MethodGet, path, nil, "")
		if response.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d", path, response.StatusCode)
		}
		response.Body.Close()
	}

	container := protocol.Container{ContainerID: "1234567890abcdef", Name: "web", Image: "nginx:latest", State: "running", Status: "Up", DetailsComplete: true}
	report := protocol.Report{ProtocolVersion: protocol.Version, ReportID: "docker-report-with-sufficient-length", AgentVersion: "test", SampledAt: time.Now().UTC(), Docker: protocol.DockerModule{ModuleState: protocol.ModuleState{Success: true, Complete: true}, Data: &protocol.DockerSnapshot{Containers: []protocol.Container{container}}}}
	response = client.agentCall(t, http.MethodPost, "/api/v1/agent/report", report, token)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("valid docker report status=%d", response.StatusCode)
	}
	response.Body.Close()

	report.ReportID = "duplicate-docker-report-length-ok"
	report.Docker.Data.Containers = append(report.Docker.Data.Containers, container)
	response = client.agentCall(t, http.MethodPost, "/api/v1/agent/report", report, token)
	if response.StatusCode != http.StatusBadRequest {
		t.Fatalf("duplicate container status=%d", response.StatusCode)
	}
	response.Body.Close()
}

type testClient struct {
	workspace string
	handler   http.Handler
	cookies   map[string]*http.Cookie
}

func (c *testClient) agentCall(t *testing.T, method, path string, body any, token string) *http.Response {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, "http://noderivo.test"+path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()
	c.handler.ServeHTTP(recorder, req)
	return recorder.Result()
}

func (c *testClient) bearerCall(t *testing.T, method, path string, body any, token string) *http.Response {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	req := httptest.NewRequest(method, "http://noderivo.test"+path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()
	c.handler.ServeHTTP(recorder, req)
	return recorder.Result()
}

func newTestClient(handler http.Handler) *testClient {
	return &testClient{handler: handler, cookies: make(map[string]*http.Cookie)}
}

func (c *testClient) call(t *testing.T, method, path string, body any, csrf string) *http.Response {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	req := httptest.NewRequest(method, "http://noderivo.test"+path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
		req.Header.Set("X-Workspace-ID", c.workspace)
	}
	for _, cookie := range c.cookies {
		req.AddCookie(cookie)
	}
	recorder := httptest.NewRecorder()
	c.handler.ServeHTTP(recorder, req)
	response := recorder.Result()
	if response.StatusCode == 200 && (path == "/api/v1/auth/login" || path == "/api/v1/auth/workspace") {
		var payload struct{ User domain.User }
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		c.workspace = payload.User.WorkspaceID
	}
	for _, cookie := range response.Cookies() {
		if cookie.MaxAge < 0 {
			delete(c.cookies, cookie.Name)
		} else {
			c.cookies[cookie.Name] = cookie
		}
	}
	return response
}

func decode(t *testing.T, response *http.Response, dst any) {
	t.Helper()
	defer response.Body.Close()
	if err := json.NewDecoder(response.Body).Decode(dst); err != nil {
		t.Fatal(err)
	}
}
func (c *testClient) cookie(t *testing.T, name string) string {
	t.Helper()
	cookie, ok := c.cookies[name]
	if !ok {
		t.Fatalf("cookie %s missing", name)
	}
	return cookie.Value
}
func stringPtr(v string) *string { return &v }
func intPtr(v int) *int          { return &v }

type memoryStore struct {
	passwordHash  string
	users         map[string]domain.User
	userHashes    map[string]string
	mu            sync.Mutex
	sessions      map[string]domain.Session
	nodes         map[string]domain.Node
	tokenHash     string
	next          int
	lastSeen      time.Time
	report        protocol.Report
	projects      []domain.ComposeProject
	containers    []domain.Container
	problems      []domain.Problem
	overview      domain.Overview
	services      map[string]domain.Service
	serviceLinks  map[string][]domain.BusinessServiceLink
	businesses    map[string]domain.Business
	candidates    map[string]domain.ServiceCandidate
	cliTokens     map[string]domain.CLIToken
	auditID       string
	auditStatus   string
	auditInput    domain.TunnelAuditInput
	upgradeTarget string
	upgradeStatus string
}

func (m *memoryStore) GetResourceAccessPolicy(_ context.Context, resourceID string) (store.AccessPolicy, error) {
	return store.AccessPolicy{ResourceID: resourceID, WorkspaceID: "admin-workspace", Level: "standard", Revision: 1}, nil
}
func (m *memoryStore) SetResourceAccessPolicy(_ context.Context, resourceID, userID, level string) (store.AccessPolicy, error) {
	return store.AccessPolicy{ResourceID: resourceID, WorkspaceID: "admin-workspace", Level: level, Revision: 2}, nil
}
func (m *memoryStore) GetServiceAccessPolicy(context.Context, string) (string, error) {
	return "standard", nil
}
func (m *memoryStore) ResourceServiceIDs(context.Context, string) ([]string, error) { return nil, nil }

func newMemoryAPI(fake *memoryStore, logger *slog.Logger, username, hash string, ttl time.Duration, secure bool) *API {
	fake.passwordHash = hash
	fake.users["admin"] = domain.User{ID: "admin-user", Username: "admin", Role: "admin", Status: "active", WorkspaceID: "admin-workspace"}
	fake.userHashes["admin"] = hash
	return New(fake, logger, username, hash, ttl, secure)
}

func (m *memoryStore) AuthenticateUser(_ context.Context, username string) (domain.User, string, error) {
	user, ok := m.users[username]
	if !ok || user.Status != "active" {
		return domain.User{}, "", store.ErrNotFound
	}
	return user, m.userHashes[username], nil
}
func (m *memoryStore) ListUsers(context.Context) ([]domain.User, error) {
	items := make([]domain.User, 0, len(m.users))
	for _, user := range m.users {
		items = append(items, user)
	}
	return items, nil
}
func (m *memoryStore) CreateUser(_ context.Context, username, email, hash string) (domain.User, error) {
	if _, exists := m.users[username]; exists {
		return domain.User{}, errors.New("duplicate user")
	}
	m.next++
	user := domain.User{ID: "user-" + string(rune('0'+m.next)), Username: username, Email: email, Role: "user", Status: "active", WorkspaceID: "workspace-" + string(rune('0'+m.next))}
	m.users[username] = user
	m.userHashes[username] = hash
	return user, nil
}
func (m *memoryStore) SetUserEmail(_ context.Context, id, email string) (domain.User, error) {
	for name, user := range m.users {
		if user.ID == id {
			user.Email = email
			m.users[name] = user
			return user, nil
		}
	}
	return domain.User{}, store.ErrNotFound
}
func (m *memoryStore) SetUserStatus(_ context.Context, id, status string) (domain.User, error) {
	for name, user := range m.users {
		if user.ID == id && user.Role == "user" {
			user.Status = status
			m.users[name] = user
			if status == "disabled" {
				m.revokeUserCredentials(id)
			}
			return user, nil
		}
	}
	return domain.User{}, store.ErrNotFound
}
func (m *memoryStore) ResetUserPassword(_ context.Context, id, hash string) (domain.User, error) {
	for name, user := range m.users {
		if user.ID == id && user.Role == "user" {
			m.userHashes[name] = hash
			m.revokeUserCredentials(id)
			return user, nil
		}
	}
	return domain.User{}, store.ErrNotFound
}
func (m *memoryStore) ChangePassword(_ context.Context, id, current, newHash string) error {
	for name, user := range m.users {
		if user.ID == id {
			if bcrypt.CompareHashAndPassword([]byte(m.userHashes[name]), []byte(current)) != nil {
				return store.ErrInvalidCredentials
			}
			m.userHashes[name] = newHash
			m.revokeUserCredentials(id)
			return nil
		}
	}
	return store.ErrNotFound
}
func (m *memoryStore) revokeUserCredentials(id string) {
	for hash, session := range m.sessions {
		if session.User.ID == id {
			delete(m.sessions, hash)
		}
	}
	for hash, token := range m.cliTokens {
		if token.User.ID == id {
			delete(m.cliTokens, hash)
		}
	}
}
func (m *memoryStore) ListTunnelAudits(context.Context, int) ([]domain.TunnelAudit, error) {
	return []domain.TunnelAudit{}, nil
}

func newMemoryStore() *memoryStore {
	return &memoryStore{sessions: map[string]domain.Session{}, nodes: map[string]domain.Node{}, services: map[string]domain.Service{}, serviceLinks: map[string][]domain.BusinessServiceLink{}, businesses: map[string]domain.Business{}, candidates: map[string]domain.ServiceCandidate{}, cliTokens: map[string]domain.CLIToken{}, users: map[string]domain.User{}, userHashes: map[string]string{}}
}
func (m *memoryStore) userByID(id string) domain.User {
	for _, user := range m.users {
		if user.ID == id {
			return user
		}
	}
	return domain.User{}
}
func (m *memoryStore) CreateSession(_ context.Context, h, csrf, userID string, expires time.Time, _ ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessions[h] = domain.Session{ID: h, CSRFHash: csrf, AuthenticatedAt: time.Now(), ExpiresAt: expires, User: m.userByID(userID)}
	return nil
}
func (m *memoryStore) GetSession(_ context.Context, h string) (domain.Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[h]
	if !ok || time.Now().After(s.ExpiresAt) || m.users[s.User.Username].Status != "active" {
		return domain.Session{}, store.ErrNotFound
	}
	return s, nil
}
func (m *memoryStore) DeleteSession(_ context.Context, h string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sessions, h)
	return nil
}
func (m *memoryStore) DeleteExpiredSessions(context.Context) error { return nil }
func (m *memoryStore) ListBusinesses(context.Context) ([]domain.Business, error) {
	out := make([]domain.Business, 0, len(m.businesses))
	for _, business := range m.businesses {
		out = append(out, business)
	}
	return out, nil
}
func (m *memoryStore) CreateBusiness(_ context.Context, in domain.BusinessInput) (domain.Business, error) {
	m.next++
	now := time.Now()
	business := domain.Business{ID: "business-" + string(rune('0'+m.next)), Slug: in.Slug, Name: in.Name, Description: in.Description, CreatedAt: now, UpdatedAt: now}
	m.businesses[business.ID] = business
	return business, nil
}
func (m *memoryStore) GetBusinessBySlug(_ context.Context, slug string) (domain.Business, error) {
	for _, business := range m.businesses {
		if business.Slug == slug {
			return business, nil
		}
	}
	return domain.Business{}, store.ErrNotFound
}
func (m *memoryStore) ListBusinessServices(_ context.Context, businessID string) ([]domain.Service, error) {
	out := []domain.Service{}
	for _, service := range m.services {
		if service.BusinessID != nil && *service.BusinessID == businessID {
			out = append(out, service)
		}
	}
	return out, nil
}
func (m *memoryStore) ListServiceBusinessLinks(_ context.Context, serviceID string) ([]domain.BusinessServiceLink, error) {
	return append([]domain.BusinessServiceLink(nil), m.serviceLinks[serviceID]...), nil
}
func (m *memoryStore) ReplaceServiceBusinessLinks(_ context.Context, serviceID string, links []domain.BusinessServiceLink) error {
	service, ok := m.services[serviceID]
	if !ok {
		return store.ErrNotFound
	}
	m.serviceLinks[serviceID] = append([]domain.BusinessServiceLink(nil), links...)
	service.BusinessID = nil
	for _, link := range links {
		if link.IsPrimary {
			id := link.BusinessID
			service.BusinessID = &id
			break
		}
	}
	m.services[serviceID] = service
	return nil
}
func (m *memoryStore) ListServiceCandidates(_ context.Context, state string) ([]domain.ServiceCandidate, error) {
	out := []domain.ServiceCandidate{}
	for _, item := range m.candidates {
		if state == "" || item.State == state {
			out = append(out, item)
		}
	}
	return out, nil
}
func (m *memoryStore) GetServiceCandidate(_ context.Context, id string) (domain.ServiceCandidate, error) {
	candidate, ok := m.candidates[id]
	if !ok {
		return domain.ServiceCandidate{}, store.ErrNotFound
	}
	return candidate, nil
}
func (m *memoryStore) ClassifyServiceCandidate(_ context.Context, id string, input domain.CandidateClassificationInput) (domain.Component, error) {
	candidate, ok := m.candidates[id]
	if !ok {
		return domain.Component{}, store.ErrNotFound
	}
	if candidate.State != "PENDING" {
		return domain.Component{}, store.ErrCandidateFinalized
	}
	componentID, name, slug, kind := input.ComponentID, input.Name, input.Slug, input.Kind
	if input.Mode == "new" {
		componentID = "classified-" + id
		service := domain.Service{ID: componentID, NodeID: candidate.NodeID, NodeName: candidate.NodeName, Name: name, Slug: slug, Type: kind, Status: candidate.Status, RuntimeType: candidate.RuntimeType, RuntimeRef: candidate.RuntimeRef, EndpointType: candidate.EndpointType, EndpointHost: candidate.EndpointHost, EndpointPort: candidate.EndpointPort, InternalHost: candidate.InternalHost, InternalPort: candidate.InternalPort, Source: "manual"}
		m.services[service.ID] = service
	} else if service, exists := m.services[componentID]; exists {
		name, slug, kind = service.Name, service.Slug, service.Type
	} else {
		return domain.Component{}, store.ErrNotFound
	}
	links := make([]domain.BusinessServiceLink, 0, len(input.BusinessIDs))
	for index, businessID := range input.BusinessIDs {
		links = append(links, domain.BusinessServiceLink{BusinessID: businessID, RelationType: map[bool]string{true: "owner", false: "shared"}[index == 0], IsPrimary: index == 0})
	}
	m.serviceLinks[componentID] = links
	candidate.State = "CLASSIFIED"
	candidate.ClassifiedComponentID = &componentID
	m.candidates[id] = candidate
	return domain.Component{ID: componentID, Name: name, Slug: slug, Kind: kind, Status: candidate.Status}, nil
}
func (m *memoryStore) IgnoreServiceCandidate(_ context.Context, id string) (domain.ServiceCandidate, error) {
	candidate, ok := m.candidates[id]
	if !ok {
		return domain.ServiceCandidate{}, store.ErrNotFound
	}
	if candidate.State != "PENDING" {
		return domain.ServiceCandidate{}, store.ErrCandidateFinalized
	}
	candidate.State = "IGNORED"
	m.candidates[id] = candidate
	return candidate, nil
}
func (m *memoryStore) ListServices(_ context.Context, nodeID string) ([]domain.Service, error) {
	out := []domain.Service{}
	for _, service := range m.services {
		if nodeID == "" || service.NodeID == nodeID {
			out = append(out, service)
		}
	}
	return out, nil
}
func (m *memoryStore) CreateService(_ context.Context, in domain.ServiceInput) (domain.Service, error) {
	m.next++
	service := domain.Service{ID: "service-" + string(rune('0'+m.next)), BusinessID: in.BusinessID, NodeID: in.NodeID, Name: in.Name, Slug: in.Slug, Type: in.Type, Version: in.Version, Status: in.Status, RuntimeType: in.RuntimeType, RuntimeRef: in.RuntimeRef, EndpointType: in.EndpointType, EndpointHost: in.EndpointHost, EndpointPort: in.EndpointPort, InternalHost: in.InternalHost, InternalPort: in.InternalPort, Source: "manual"}
	if node, ok := m.nodes[in.NodeID]; ok {
		service.NodeName = node.Name
	} else {
		return domain.Service{}, store.ErrNotFound
	}
	m.services[service.ID] = service
	if in.BusinessID != nil {
		if business, ok := m.businesses[*in.BusinessID]; ok {
			service.BusinessSlug = &business.Slug
			m.services[service.ID] = service
		}
	}
	return service, nil
}
func (m *memoryStore) GetService(_ context.Context, id string) (domain.Service, error) {
	service, ok := m.services[id]
	if !ok {
		return domain.Service{}, store.ErrNotFound
	}
	return service, nil
}
func (m *memoryStore) UpdateService(_ context.Context, id string, in domain.ServiceInput) (domain.Service, error) {
	if _, ok := m.services[id]; !ok {
		return domain.Service{}, store.ErrNotFound
	}
	delete(m.services, id)
	before := m.next
	service, err := m.CreateService(context.Background(), in)
	delete(m.services, service.ID)
	m.next = before
	service.ID = id
	m.services[id] = service
	return service, err
}
func (m *memoryStore) DeleteService(_ context.Context, id string) error {
	if _, ok := m.services[id]; !ok {
		return store.ErrNotFound
	}
	delete(m.services, id)
	return nil
}
func (m *memoryStore) ValidateDockerTunnelTarget(_ context.Context, _ domain.Service) error {
	return nil
}

func (m *memoryStore) GetServiceBySelector(_ context.Context, selector string) (domain.Service, error) {
	if device, ok := strings.CutSuffix(selector, ":ssh"); ok && device != "" && !strings.Contains(device, ":") {
		for _, service := range m.services {
			if (service.NodeID == device || service.NodeName == device) && service.Type == domain.ServiceTypeSSH && service.Slug == domain.SSHServiceSlug && service.Source == domain.SSHServiceSource {
				return service, nil
			}
		}
		return domain.Service{}, store.ErrNotFound
	}
	if parts := strings.SplitN(selector, "/", 2); len(parts) == 2 {
		for _, business := range m.businesses {
			if business.Slug != parts[0] {
				continue
			}
			for _, service := range m.services {
				if service.BusinessID != nil && *service.BusinessID == business.ID && (service.Slug == parts[1] || service.Name == parts[1]) {
					return service, nil
				}
			}
		}
	}
	for _, service := range m.services {
		if service.ID == selector || service.Name == selector || service.NodeName+"/"+service.Name == selector {
			return service, nil
		}
	}
	return domain.Service{}, store.ErrNotFound
}
func (m *memoryStore) CreateCLIToken(_ context.Context, name, hash, userID string, expires time.Time, _ ...string) (string, error) {
	m.next++
	token := domain.CLIToken{ID: "cli-token-" + string(rune('0'+m.next)), Name: name, ExpiresAt: expires, User: m.userByID(userID)}
	m.cliTokens[hash] = token
	return token.ID, nil
}
func (m *memoryStore) AuthenticateCLIToken(_ context.Context, hash string) (domain.CLIToken, error) {
	token, ok := m.cliTokens[hash]
	if !ok || time.Now().After(token.ExpiresAt) || m.users[token.User.Username].Status != "active" {
		return domain.CLIToken{}, store.ErrNotFound
	}
	return token, nil
}
func (m *memoryStore) RevokeCLIToken(_ context.Context, id string) error {
	for hash, token := range m.cliTokens {
		if token.ID == id {
			delete(m.cliTokens, hash)
			return nil
		}
	}
	return store.ErrNotFound
}
func (m *memoryStore) CreateTunnelAudit(_ context.Context, _, _ string, in domain.TunnelAuditInput) (string, error) {
	if _, ok := m.services[in.ServiceID]; !ok {
		return "", store.ErrNotFound
	}
	m.auditID = "audit-1"
	m.auditStatus = "CREATED"
	m.auditInput = in
	return m.auditID, nil
}
func (m *memoryStore) UpdateTunnelAudit(_ context.Context, id, _ string, status string, _ *string) error {
	if id != m.auditID {
		return store.ErrNotFound
	}
	m.auditStatus = status
	return nil
}
func (m *memoryStore) FinalizeRelayTunnelAudit(_ context.Context, id, status, _, _ string, _, _ int64) error {
	if id != m.auditID {
		return store.ErrNotFound
	}
	m.auditStatus = status
	return nil
}
func (m *memoryStore) ActivateRelayTunnelAudit(_ context.Context, id, _ string, _ string) error {
	if id != m.auditID {
		return store.ErrNotFound
	}
	m.auditStatus = "ACTIVE"
	return nil
}
func (m *memoryStore) ListNodes(context.Context, int, int) ([]domain.Node, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]domain.Node, 0, len(m.nodes))
	for _, n := range m.nodes {
		out = append(out, n)
	}
	return out, nil
}
func (m *memoryStore) GetNodeBySelector(_ context.Context, selector string) (domain.Node, error) {
	var found *domain.Node
	for _, node := range m.nodes {
		if node.ID == selector || node.Name == selector {
			if found != nil {
				return domain.Node{}, store.ErrNotFound
			}
			copy := node
			found = &copy
		}
	}
	if found == nil {
		return domain.Node{}, store.ErrNotFound
	}
	return *found, nil
}
func (m *memoryStore) CreateNode(_ context.Context, in domain.NodeInput) (domain.Node, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	now := time.Now()
	n := domain.Node{ID: "node-" + string(rune('0'+m.next)), Name: in.Name, IPAddress: in.IPAddress, Provider: in.Provider, Region: in.Region, SSHHostAlias: in.SSHHostAlias, Environment: in.Environment, Purpose: in.Purpose, Owner: in.Owner, Criticality: in.Criticality, ProtectionMode: in.ProtectionMode, ManualRoles: in.ManualRoles, RoleOverrides: in.RoleOverrides, Status: "UNKNOWN", CreatedAt: now, UpdatedAt: now}
	m.nodes[n.ID] = n
	return n, nil
}
func (m *memoryStore) GetNode(_ context.Context, id string) (domain.Node, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, ok := m.nodes[id]
	if !ok {
		return domain.Node{}, store.ErrNotFound
	}
	return n, nil
}
func (m *memoryStore) GetNodeMetrics(context.Context, string) (domain.NodeMetrics, error) {
	return domain.NodeMetrics{}, store.ErrNotFound
}
func (m *memoryStore) ListNodeComposeProjects(context.Context, string) ([]domain.ComposeProject, error) {
	return m.projects, nil
}
func (m *memoryStore) ListNodeContainers(context.Context, string, int, int) ([]domain.Container, error) {
	return m.containers, nil
}
func (m *memoryStore) ListNodeSystemServices(context.Context, string) ([]domain.SystemService, error) {
	return nil, nil
}
func (m *memoryStore) ListNodeIngressRoutes(context.Context, string) ([]domain.IngressRoute, error) {
	return nil, nil
}
func (m *memoryStore) ListBusinessGroupingRules(context.Context) ([]domain.BusinessGroupingRule, error) {
	return nil, nil
}
func (m *memoryStore) UpsertBusinessGroupingRule(context.Context, domain.BusinessGroupingRule) error {
	return nil
}
func (m *memoryStore) DeleteBusinessGroupingRule(context.Context, string) error { return nil }
func (m *memoryStore) ListNodeEvents(context.Context, string, int) ([]domain.ResourceEvent, error) {
	return nil, nil
}
func (m *memoryStore) GetContainer(_ context.Context, id string) (domain.Container, error) {
	for _, container := range m.containers {
		if container.ID == id {
			return container, nil
		}
	}
	return domain.Container{}, store.ErrNotFound
}
func (m *memoryStore) GetOverview(context.Context, time.Duration, time.Duration) (domain.Overview, error) {
	return m.overview, nil
}
func (m *memoryStore) ListProblems(context.Context, int, int, time.Duration, time.Duration) ([]domain.Problem, error) {
	return m.problems, nil
}
func (m *memoryStore) ReconcileProblems(context.Context, time.Duration, time.Duration) error {
	return nil
}
func (m *memoryStore) UpdateNode(_ context.Context, id string, in domain.NodeInput) (domain.Node, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n, ok := m.nodes[id]
	if !ok {
		return domain.Node{}, store.ErrNotFound
	}
	n.Name = in.Name
	n.IPAddress = in.IPAddress
	n.Provider = in.Provider
	n.Region = in.Region
	n.SSHHostAlias = in.SSHHostAlias
	n.Environment = in.Environment
	n.Purpose = in.Purpose
	n.Owner = in.Owner
	n.Criticality = in.Criticality
	n.ProtectionMode = in.ProtectionMode
	n.ManualRoles = in.ManualRoles
	n.RoleOverrides = in.RoleOverrides
	n.UpdatedAt = time.Now()
	m.nodes[id] = n
	return n, nil
}
func (m *memoryStore) DeleteNode(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.nodes[id]; !ok {
		return store.ErrNotFound
	}
	delete(m.nodes, id)
	m.tokenHash = ""
	return nil
}
func (m *memoryStore) ReplaceNodeToken(_ context.Context, id, hash string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.nodes[id]; !ok {
		return store.ErrNotFound
	}
	m.tokenHash = hash
	return nil
}
func (m *memoryStore) RevokeNodeToken(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.nodes[id]; !ok {
		return store.ErrNotFound
	}
	m.tokenHash = ""
	return nil
}
func (m *memoryStore) AuthenticateNodeToken(_ context.Context, hash string) (string, error) {
	if hash != m.tokenHash {
		return "", store.ErrNotFound
	}
	return "node-1", nil
}
func (m *memoryStore) TouchNode(_ context.Context, nodeID, version string) error {
	m.lastSeen = time.Now()
	node := m.nodes[nodeID]
	node.AgentVersion = stringPtr(version)
	m.nodes[nodeID] = node
	return nil
}

func (m *memoryStore) ApplyInventory(_ context.Context, nodeID, version string, inventory protocol.Inventory, observedAt time.Time) error {
	node, ok := m.nodes[nodeID]
	if !ok {
		return store.ErrNotFound
	}
	node.AgentVersion = &version
	node.Hostname = &inventory.Hostname
	node.OS = &inventory.OS
	node.OSVersion = &inventory.OSVersion
	node.Architecture = &inventory.Architecture
	node.CPUCores = &inventory.CPUCores
	node.MemoryTotal = &inventory.MemoryTotal
	node.LocalNetwork = domain.LocalNetwork{PrimaryAddress: inventory.PrimaryLocalAddress, Interfaces: inventory.Interfaces, ObservedAt: &observedAt, ChangedAt: &observedAt}
	node.Identity = domain.MachineIdentity{NodeID: nodeID, Hostname: node.Hostname, OS: node.OS, OSVersion: node.OSVersion, Architecture: node.Architecture, AgentVersion: node.AgentVersion}
	if inventory.MachineID != "" {
		node.Identity.MachineID = &inventory.MachineID
	}
	m.nodes[nodeID] = node
	return nil
}

func (m *memoryStore) ObserveNodeSource(_ context.Context, nodeID, address string, observedAt time.Time) error {
	node, ok := m.nodes[nodeID]
	if !ok {
		return store.ErrNotFound
	}
	node.ObservedSource = &domain.NetworkObservation{Address: address, ObservedAt: observedAt, ChangedAt: observedAt}
	m.nodes[nodeID] = node
	return nil
}
func (m *memoryStore) RequestAgentUpgrade(_ context.Context, nodeID, version string) error {
	if _, ok := m.nodes[nodeID]; !ok {
		return store.ErrNotFound
	}
	m.upgradeTarget, m.upgradeStatus = version, "REQUESTED"
	return nil
}
func (m *memoryStore) UpdateAgentUpgrade(_ context.Context, nodeID, version, status, _ string) error {
	if _, ok := m.nodes[nodeID]; !ok || (m.upgradeTarget != "" && m.upgradeTarget != version) {
		return store.ErrNotFound
	}
	m.upgradeTarget, m.upgradeStatus = version, status
	return nil
}
func (m *memoryStore) ApplyReport(_ context.Context, _ string, report protocol.Report) (bool, error) {
	m.report = report
	return true, nil
}
