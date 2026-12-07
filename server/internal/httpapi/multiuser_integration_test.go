package httpapi

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/miaonex/noderivo/internal/gateway"
	"github.com/miaonex/noderivo/internal/protocol"
	"github.com/miaonex/noderivo/server/internal/database"
	"github.com/miaonex/noderivo/server/internal/domain"
	"github.com/miaonex/noderivo/server/internal/id"
	"github.com/miaonex/noderivo/server/internal/store"
	serverTunnel "github.com/miaonex/noderivo/server/internal/tunnel"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/crypto/ssh"
)

func newMultiuserTestDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	rawURL := strings.TrimSpace(os.Getenv("NODERIVO_TEST_DATABASE_URL"))
	if rawURL == "" {
		t.Skip("set NODERIVO_TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, rawURL)
	if err != nil {
		t.Fatal(err)
	}
	var super bool
	if err := admin.QueryRow(ctx, `SELECT rolsuper FROM pg_roles WHERE rolname=current_user`).Scan(&super); err != nil {
		t.Fatal(err)
	}
	if super {
		t.Fatal("multiuser isolation test requires a non-superuser PostgreSQL role")
	}
	name := fmt.Sprintf("noderivo_http_multiuser_%d", time.Now().UnixNano())
	identifier := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+identifier); err != nil {
		t.Fatal(err)
	}
	config, err := pgxpool.ParseConfig(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Database = name
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, `SET noderivo.system='true'`)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		cleanupCtx, cancel := context.WithTimeout(context.Background(), time.Second*30)
		defer cancel()
		for {
			_, err := admin.Exec(cleanupCtx, "DROP DATABASE IF EXISTS "+identifier)
			if err == nil {
				break
			}
			if cleanupCtx.Err() != nil {
				t.Errorf("cleanup test database: %v", err)
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		admin.Close()
	})
	return pool
}

func TestTwoUserHTTPAuthorizationWithPostgres(t *testing.T) {
	pool := newMultiuserTestDatabase(t)
	ctx := context.Background()
	adminHash, _ := bcrypt.GenerateFromPassword([]byte("admin-original-password"), bcrypt.MinCost)
	if err := database.Migrate(ctx, pool, "admin", string(adminHash)); err != nil {
		t.Fatal(err)
	}
	api := New(store.NewPostgres(pool), slog.New(slog.NewTextHandler(io.Discard, nil)), "admin", string(adminHash), time.Hour, false)
	handler := api.Handler()
	admin, user := newTestClient(handler), newTestClient(handler)
	login := func(client *testClient, username, password string) string {
		response := client.call(t, http.MethodPost, "/api/v1/auth/login", map[string]string{"username": username, "password": password}, "")
		if response.StatusCode != http.StatusOK {
			t.Fatalf("%s login: %d", username, response.StatusCode)
		}
		response.Body.Close()
		return client.cookie(t, csrfCookie)
	}
	adminCSRF := login(admin, "admin", "admin-original-password")
	response := admin.call(t, http.MethodPost, "/api/v1/admin/users", map[string]string{"username": "亚娟", "password": "user-original-password"}, adminCSRF)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("create user: %d", response.StatusCode)
	}
	var createdUser domain.User
	decode(t, response, &createdUser)
	userCSRF := login(user, "亚娟", "user-original-password")
	// A workspace owner cannot delete even an unused workspace via platform governance.
	response = user.call(t, http.MethodDelete, "/api/v1/admin/workspaces/"+createdUser.WorkspaceID, nil, userCSRF)
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("owner delete: %d", response.StatusCode)
	}
	response.Body.Close()
	response = admin.call(t, http.MethodPost, "/api/v1/admin/workspaces", map[string]string{"owner_id": createdUser.ID, "name": "Unused", "request_id": "809080b2-689e-4e31-a7b4-6058cced223b"}, adminCSRF)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("create unused: %d", response.StatusCode)
	}
	var empty struct{ ID string }
	decode(t, response, &empty)
	response = admin.call(t, http.MethodDelete, "/api/v1/admin/workspaces/"+empty.ID, nil, adminCSRF)
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("admin delete unused: %d", response.StatusCode)
	}
	response.Body.Close()
	createNode := func(client *testClient, csrf, name string) domain.Node {
		response := client.call(t, http.MethodPost, "/api/v1/nodes", map[string]string{"name": name}, csrf)
		if response.StatusCode != http.StatusCreated {
			t.Fatalf("create %s Node: %d", name, response.StatusCode)
		}
		var node domain.Node
		decode(t, response, &node)
		return node
	}
	adminNode, userNode := createNode(admin, adminCSRF, "admin-node"), createNode(user, userCSRF, "yajuan-node")
	issueAgent := func(client *testClient, csrf, nodeID string) string {
		response := client.call(t, http.MethodPost, "/api/v1/nodes/"+nodeID+"/token", nil, csrf)
		if response.StatusCode != http.StatusCreated {
			t.Fatalf("issue Agent Token: %d", response.StatusCode)
		}
		var result struct {
			Token string `json:"token"`
		}
		decode(t, response, &result)
		return result.Token
	}
	adminAgent, userAgent := issueAgent(admin, adminCSRF, adminNode.ID), issueAgent(user, userCSRF, userNode.ID)
	heartbeat := protocol.Heartbeat{ProtocolVersion: protocol.Version, AgentVersion: "test", SentAt: time.Now().UTC()}
	for _, token := range []string{adminAgent, userAgent} {
		response := user.agentCall(t, http.MethodPost, "/api/v1/agent/heartbeat", heartbeat, token)
		if response.StatusCode != http.StatusNoContent {
			t.Fatalf("Agent heartbeat: %d", response.StatusCode)
		}
		response.Body.Close()
	}
	unregisterAdmin := api.tunnels.RegisterAgent(adminNode.ID, func(protocol.ControlMessage) error { return nil }, func() {})
	defer unregisterAdmin()
	unregisterUser := api.tunnels.RegisterAgent(userNode.ID, func(protocol.ControlMessage) error { return nil }, func() {})
	defer unregisterUser()
	response = user.call(t, http.MethodGet, "/api/v1/nodes/"+adminNode.ID, nil, "")
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("cross Node read: %d", response.StatusCode)
	}
	response.Body.Close()
	response = user.call(t, http.MethodGet, "/api/v1/resources", nil, "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("Resource list: %d", response.StatusCode)
	}
	var resources struct {
		Items []domain.Component `json:"items"`
	}
	decode(t, response, &resources)
	if len(resources.Items) != 1 {
		t.Fatalf("user Resources=%d, want 1", len(resources.Items))
	}
	var adminSSH, userSSH string
	if err := pool.QueryRow(ctx, `SELECT p.legacy_service_id::text FROM component_placements p WHERE p.node_id=$1 AND p.target_type='ssh'`, adminNode.ID).Scan(&adminSSH); err != nil {
		t.Fatal(err)
	}
	userSSH = resources.Items[0].ID
	response = user.call(t, http.MethodGet, "/api/v1/resources/"+adminSSH, nil, "")
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("cross Resource read: %d", response.StatusCode)
	}
	response.Body.Close()
	cliLogin := func(username, password string) string {
		response := user.call(t, http.MethodPost, "/api/v1/cli/login", map[string]string{"username": username, "password": password}, "")
		if response.StatusCode != http.StatusCreated {
			t.Fatalf("%s CLI login: %d", username, response.StatusCode)
		}
		var result struct {
			Token string `json:"token"`
		}
		decode(t, response, &result)
		return result.Token
	}
	adminCLI, userCLI := cliLogin("admin", "admin-original-password"), cliLogin("亚娟", "user-original-password")
	response = user.bearerCall(t, http.MethodGet, "/api/v1/cli/connect?selector="+adminSSH+":ssh", nil, userCLI)
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("cross selector: %d", response.StatusCode)
	}
	response.Body.Close()
	response = user.bearerCall(t, http.MethodGet, "/api/v1/cli/connect?selector="+userSSH+":ssh", nil, userCLI)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("own selector: %d", response.StatusCode)
	}
	response.Body.Close()
	response = user.bearerCall(t, http.MethodPost, "/api/tunnel-sessions", map[string]any{"service_id": adminSSH, "local_port": 31000}, userCLI)
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("cross service_id Tunnel: %d", response.StatusCode)
	}
	response.Body.Close()
	response = user.bearerCall(t, http.MethodPost, "/api/tunnel-sessions", map[string]any{"service_id": userSSH, "local_port": 31001}, userCLI)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("own Tunnel: %d", response.StatusCode)
	}
	var session struct {
		SessionID string `json:"session_id"`
	}
	decode(t, response, &session)
	response = user.bearerCall(t, http.MethodGet, "/api/tunnel-sessions/"+session.SessionID, nil, adminCLI)
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("cross Token session status: %d", response.StatusCode)
	}
	response.Body.Close()
	var owner, workspace string
	if err := pool.QueryRow(ctx, `SELECT user_id::text,workspace_id::text FROM tunnel_audits WHERE tunnel_session_id=$1 OR (service_id=$2 AND status='CONNECTING') ORDER BY started_at DESC LIMIT 1`, session.SessionID, userSSH).Scan(&owner, &workspace); err != nil {
		t.Fatal(err)
	}
	if owner != createdUser.ID || workspace != createdUser.WorkspaceID {
		t.Fatalf("Tunnel Audit owner mismatch: user=%s workspace=%s", owner, workspace)
	}
	api.tunnels.Close(session.SessionID, "client_closed")
	for deadline := time.Now().Add(5 * time.Second); ; {
		var status string
		if err := pool.QueryRow(ctx, `SELECT status FROM tunnel_audits WHERE tunnel_session_id=$1`, session.SessionID).Scan(&status); err == nil && status == "CLOSED" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Tunnel audit did not close")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var adminWorkspace string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM workspaces WHERE owner_user_id=(SELECT id FROM users WHERE username='admin')`).Scan(&adminWorkspace); err != nil {
		t.Fatal(err)
	}
	response = admin.call(t, http.MethodPost, "/api/v1/workspaces/"+adminWorkspace+"/members", map[string]string{"username": "亚娟"}, adminCSRF)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("add Workspace member: %d", response.StatusCode)
	}
	response.Body.Close()
	response = user.call(t, http.MethodPost, "/api/v1/auth/workspace", map[string]string{"workspace_id": adminWorkspace}, userCSRF)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("switch to member Workspace: %d", response.StatusCode)
	}
	response.Body.Close()
	response = user.call(t, http.MethodGet, "/api/v1/nodes/"+adminNode.ID, nil, "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("member cannot read Workspace Node: %d", response.StatusCode)
	}
	response.Body.Close()
	response = user.call(t, http.MethodPost, "/api/v1/nodes", map[string]string{"name": "forbidden-member-node"}, userCSRF)
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("member mutated Workspace: %d", response.StatusCode)
	}
	response.Body.Close()
	response = admin.call(t, http.MethodDelete, "/api/v1/workspaces/"+adminWorkspace+"/members/"+createdUser.ID, nil, adminCSRF)
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("remove Workspace member: %d", response.StatusCode)
	}
	response.Body.Close()
	response = user.call(t, http.MethodGet, "/api/v1/nodes/"+adminNode.ID, nil, "")
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("removed member retained Workspace Node: %d", response.StatusCode)
	}
	response.Body.Close()
	response = user.call(t, http.MethodPost, "/api/v1/nodes", map[string]string{"name": "stale-after-removal"}, userCSRF)
	defer response.Body.Close()
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("removed member stale write: %d", response.StatusCode)
	}
	var writes int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM nodes WHERE name='stale-after-removal'`).Scan(&writes); err != nil || writes != 0 {
		t.Fatalf("unexpected write after removal: count=%d err=%v", writes, err)
	}
}

func TestLocalSSHAndPostgresRelayGoldenPaths(t *testing.T) {
	pool := newMultiuserTestDatabase(t)
	ctx := context.Background()
	adminHash, _ := bcrypt.GenerateFromPassword([]byte("admin-golden-password"), bcrypt.MinCost)
	if err := database.Migrate(ctx, pool, "admin", string(adminHash)); err != nil {
		t.Fatal(err)
	}
	st := store.NewPostgres(pool)
	adminUser, _, err := st.AuthenticateUser(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	userHash, _ := bcrypt.GenerateFromPassword([]byte("user-golden-password"), bcrypt.MinCost)
	user, err := st.CreateUser(ctx, "亚娟", "", string(userHash))
	if err != nil {
		t.Fatal(err)
	}
	createNode := func(owner domain.User, name string) (domain.Node, string, string) {
		scope := store.WithWorkspace(ctx, owner.WorkspaceID)
		node, err := st.CreateNode(scope, domain.NodeInput{Name: name, Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}})
		if err != nil {
			t.Fatal(err)
		}
		token, err := id.Token(32)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.ReplaceNodeToken(scope, node.ID, digest(token)); err != nil {
			t.Fatal(err)
		}
		if err := st.TouchNode(scope, node.ID, "test"); err != nil {
			t.Fatal(err)
		}
		services, err := st.ListServices(scope, node.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, service := range services {
			if service.Type == "ssh" {
				return node, token, service.ID
			}
		}
		t.Fatal("built-in SSH service missing")
		return domain.Node{}, "", ""
	}
	adminNode, adminAgent, adminSSH := createNode(adminUser, "admin-golden-node")
	userNode, userAgent, userSSH := createNode(user, "user-golden-node")
	rawURL := os.Getenv("NODERIVO_TEST_DATABASE_URL")
	parsedURL, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	pgHost, pgPortText, err := net.SplitHostPort(parsedURL.Host)
	if err != nil {
		t.Fatal(err)
	}
	var pgPort int
	if _, err := fmt.Sscanf(pgPortText, "%d", &pgPort); err != nil {
		t.Fatal(err)
	}
	pgService, err := st.CreateService(store.WithWorkspace(ctx, user.WorkspaceID), domain.ServiceInput{NodeID: userNode.ID, Name: "golden-postgres", Slug: "golden-postgres", Type: "postgres", Status: "RUNNING", RuntimeType: "systemd", EndpointType: "host", EndpointHost: pgHost, EndpointPort: pgPort})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetServiceAccessPolicy(store.WithWorkspace(ctx, user.WorkspaceID), pgService.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unmanaged endpoint inherited Resource access: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE components SET managed_at=now() WHERE id=$1`, pgService.ID); err != nil {
		t.Fatal(err)
	}
	api := New(st, slog.New(slog.NewTextHandler(io.Discard, nil)), "admin", string(adminHash), time.Hour, false)
	key := strings.Repeat("g", 32)
	customKey := strings.Repeat("h", 32)
	official := httptest.NewServer(gateway.NewHandler(key))
	defer official.Close()
	custom := httptest.NewServer(gateway.NewHandler(customKey))
	defer custom.Close()
	api.gateways = map[string]serverTunnel.Gateway{"default": {Origin: official.URL, Key: key}, user.WorkspaceID: {Origin: custom.URL, Key: customKey}}
	// Exercise the same settings endpoints as Console before connecting both clients.
	console := newTestClient(api.Handler())
	login := console.call(t, "POST", "/api/v1/auth/login", map[string]string{"username": "亚娟", "password": "user-golden-password"}, "")
	if login.StatusCode != 200 {
		t.Fatalf("Console login: %d", login.StatusCode)
	}
	login.Body.Close()
	csrf := console.cookie(t, csrfCookie)
	base := "/api/v1/workspaces/" + user.WorkspaceID
	save := func(method, path string, values map[string]string, want int) {
		t.Helper()
		resp := console.call(t, method, path, values, csrf)
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s %s: got %d, want %d", method, path, resp.StatusCode, want)
		}
	}
	checkRoute := func(want string) {
		t.Helper()
		g, err := api.nodeGateway(ctx, user.WorkspaceID, userNode.ID)
		if err != nil || g == nil || g.Origin != want {
			t.Fatalf("unexpected effective gateway, error %v", err)
		}
	}
	checkRoute(custom.URL)
	save("PATCH", base+"/settings", map[string]string{"name": "验收空间"}, 204)
	save("PUT", base+"/gateway", map[string]string{"origin": official.URL}, 204)
	checkRoute(official.URL)
	nodePath := base + "/nodes/" + userNode.ID + "/gateway"
	save("PUT", nodePath, map[string]string{"origin": "https://unregistered.example"}, 400)
	save("PUT", base+"/nodes/"+adminNode.ID+"/gateway", map[string]string{"origin": custom.URL}, 404)
	save("PUT", nodePath, map[string]string{"origin": custom.URL}, 204)
	checkRoute(custom.URL)
	save("PUT", nodePath, map[string]string{"origin": ""}, 204)
	checkRoute(official.URL)
	save("PUT", nodePath, map[string]string{"origin": custom.URL}, 204)
	settings := console.call(t, "GET", base+"/settings", nil, "")
	var saved struct {
		Preferences store.GatewayPreferences
		Gateways    []string
	}
	decode(t, settings, &saved)
	if saved.Preferences.Default != official.URL || saved.Preferences.Nodes[userNode.ID] != custom.URL || len(saved.Gateways) != 2 {
		t.Fatal("settings readback differs from saved selection")
	}
	if _, available := api.availableGateways(adminUser.WorkspaceID)[custom.URL]; available {
		t.Fatal("private gateway exposed to second workspace")
	}
	server := httptest.NewServer(api.Handler())
	defer server.Close()
	wsBase := "ws" + strings.TrimPrefix(server.URL, "http")
	control := func(token string) *websocket.Conn {
		header := http.Header{"Authorization": []string{"Bearer " + token}}
		header.Set("X-Noderivo-Control", protocol.GatewayProtocol)
		connection, _, err := websocket.Dial(ctx, wsBase+"/api/v1/agent/control", &websocket.DialOptions{HTTPHeader: header})
		if err != nil {
			t.Fatal(err)
		}
		return connection
	}
	adminControl, userControl := control(adminAgent), control(userAgent)
	defer adminControl.Close(websocket.StatusNormalClosure, "test done")
	defer userControl.Close(websocket.StatusNormalClosure, "test done")
	for _, conn := range []*websocket.Conn{adminControl, userControl} {
		if err := wsjson.Write(ctx, conn, protocol.ControlMessage{Type: protocol.ControlHeartbeat, ProtocolVersion: protocol.Version, AgentVersion: "test", SentAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	for deadline := time.Now().Add(3 * time.Second); !api.tunnels.AgentOnline(adminNode.ID) || !api.tunnels.AgentOnline(userNode.ID); {
		if time.Now().After(deadline) {
			t.Fatal("Agent controls did not connect")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cliLogin := func(username, password string) string {
		body, _ := json.Marshal(map[string]string{"username": username, "password": password, "name": "golden-cli"})
		response, err := server.Client().Post(server.URL+"/api/v1/cli/login", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusCreated {
			t.Fatalf("CLI login status=%d", response.StatusCode)
		}
		var result struct {
			Token string `json:"token"`
		}
		decode(t, response, &result)
		return result.Token
	}
	adminCLI, userCLI := cliLogin("admin", "admin-golden-password"), cliLogin("亚娟", "user-golden-password")
	type createdSession struct {
		GatewayOrigin string `json:"gateway_origin"`
		SessionID     string `json:"session_id"`
		RelayURL      string `json:"relay_url"`
		Ticket        string `json:"ticket"`
	}
	createSession := func(cliToken, serviceID string, control *websocket.Conn) (createdSession, protocol.ControlMessage) {
		body, _ := json.Marshal(map[string]any{"service_id": serviceID, "local_port": 31000, "client_version": "golden-test"})
		request, _ := http.NewRequest(http.MethodPost, server.URL+"/api/tunnel-sessions", bytes.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+cliToken)
		request.Header.Set("Content-Type", "application/json")
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != http.StatusCreated {
			t.Fatalf("Tunnel create status=%d", response.StatusCode)
		}
		var created createdSession
		decode(t, response, &created)
		readCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var command protocol.ControlMessage
		if err := wsjson.Read(readCtx, control, &command); err != nil {
			t.Fatal(err)
		}
		want := official.URL
		if cliToken == userCLI {
			want = custom.URL
		}
		if created.GatewayOrigin != want || command.GatewayOrigin != want {
			t.Fatal("incorrect Workspace gateway assignment")
		}
		return created, command
	}
	dialRelay := func(created createdSession, ticket string) (*websocket.Conn, net.Conn) {
		address, _ := gateway.Endpoint(created.GatewayOrigin, gateway.RelayPath)
		relayURL, _ := url.Parse(address)
		query := relayURL.Query()
		query.Set("session_id", created.SessionID)
		relayURL.RawQuery = query.Encode()
		header := http.Header{"Authorization": []string{"Bearer " + ticket}}
		ws, _, err := websocket.Dial(ctx, relayURL.String(), &websocket.DialOptions{HTTPHeader: header})
		if err != nil {
			t.Fatal(err)
		}
		return ws, websocket.NetConn(ctx, ws, websocket.MessageBinary)
	}
	bridge := func(created createdSession, command protocol.ControlMessage, target string) (net.Conn, func()) {
		agentWS, agentStream := dialRelay(created, command.Ticket)
		backend, err := net.DialTimeout("tcp", target, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		go func() { _, _ = io.Copy(backend, agentStream); _ = backend.Close() }()
		go func() { _, _ = io.Copy(agentStream, backend); _ = agentStream.Close() }()
		cliWS, cliStream := dialRelay(created, created.Ticket)
		return cliStream, func() {
			_ = cliStream.Close()
			_ = agentStream.Close()
			_ = backend.Close()
			_ = agentWS.Close(websocket.StatusNormalClosure, "test done")
			_ = cliWS.Close(websocket.StatusNormalClosure, "test done")
		}
	}
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	sshListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer sshListener.Close()
	sshDone := make(chan error, 2)
	go func() {
		for i := 0; i < 2; i++ {
			raw, err := sshListener.Accept()
			if err != nil {
				sshDone <- err
				return
			}
			go func() {
				defer raw.Close()
				cfg := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, password []byte) (*ssh.Permissions, error) {
					if string(password) == "golden-password" {
						return nil, nil
					}
					return nil, fmt.Errorf("wrong password")
				}}
				cfg.AddHostKey(signer)
				conn, _, _, err := ssh.NewServerConn(raw, cfg)
				if err == nil {
					_ = conn.Close()
				}
				sshDone <- err
			}()
		}
	}()
	for _, path := range []struct {
		cli, service string
		control      *websocket.Conn
	}{{adminCLI, adminSSH, adminControl}, {userCLI, userSSH, userControl}} {
		created, command := createSession(path.cli, path.service, path.control)
		if command.Endpoint == nil || command.Endpoint.Host != domain.SSHServiceHost || command.Endpoint.Port != domain.SSHServicePort {
			t.Fatalf("SSH endpoint escaped server boundary: %+v", command.Endpoint)
		}
		stream, cleanup := bridge(created, command, sshListener.Addr().String())
		clientConfig := &ssh.ClientConfig{User: "golden", Auth: []ssh.AuthMethod{ssh.Password("golden-password")}, HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second}
		conn, _, _, err := ssh.NewClientConn(stream, "golden-test", clientConfig)
		if err != nil {
			t.Fatalf("SSH handshake over Relay: %v", err)
		}
		_ = conn.Close()
		cleanup()
		if err := <-sshDone; err != nil {
			t.Fatalf("SSH server handshake: %v", err)
		}
	}
	created, command := createSession(userCLI, pgService.ID, userControl)
	if command.Endpoint == nil || command.Endpoint.Type != "tcp" || command.Endpoint.Host != pgHost || command.Endpoint.Port != pgPort {
		t.Fatalf("Postgres endpoint mismatch: %+v", command.Endpoint)
	}
	stream, cleanup := bridge(created, command, parsedURL.Host)
	defer cleanup()
	config, err := pgconn.ParseConfig(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	config.DialFunc = func(context.Context, string, string) (net.Conn, error) { return stream, nil }
	queryCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pg, err := pgconn.ConnectConfig(queryCtx, config)
	if err != nil {
		t.Fatalf("Postgres handshake over Relay: %v", err)
	}
	results, err := pg.Exec(queryCtx, "SELECT 42").ReadAll()
	if err != nil || len(results) != 1 || len(results[0].Rows) != 1 || string(results[0].Rows[0][0]) != "42" {
		t.Fatalf("Postgres query over Relay: result=%+v err=%v", results, err)
	}
	_ = pg.Close(queryCtx)
	_ = adminControl.Close(websocket.StatusNormalClosure, "Controller restart")
	_ = userControl.Close(websocket.StatusNormalClosure, "Controller restart")
	restarted := New(st, slog.New(slog.NewTextHandler(io.Discard, nil)), "admin", string(adminHash), time.Hour, false)
	restartedServer := httptest.NewServer(restarted.Handler())
	defer restartedServer.Close()
	restartedWSBase := "ws" + strings.TrimPrefix(restartedServer.URL, "http")
	for _, item := range []struct {
		token  string
		nodeID string
	}{{adminAgent, adminNode.ID}, {userAgent, userNode.ID}} {
		header := http.Header{"Authorization": []string{"Bearer " + item.token}}
		connection, _, err := websocket.Dial(ctx, restartedWSBase+"/api/v1/agent/control", &websocket.DialOptions{HTTPHeader: header})
		if err != nil {
			t.Fatalf("Agent reconnect: %v", err)
		}
		defer connection.Close(websocket.StatusNormalClosure, "test done")
		for deadline := time.Now().Add(3 * time.Second); !restarted.tunnels.AgentOnline(item.nodeID); {
			if time.Now().After(deadline) {
				t.Fatal("Agent did not reconnect")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	readOnlyClient := newTestClient(restarted.Handler())
	for _, item := range []struct{ cli, username, resource string }{{adminCLI, "admin", adminSSH}, {userCLI, "亚娟", userSSH}} {
		response := readOnlyClient.bearerCall(t, http.MethodGet, "/api/v1/cli/whoami", nil, item.cli)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("persisted CLI Token after restart: %d", response.StatusCode)
		}
		var who struct {
			Username string `json:"username"`
		}
		decode(t, response, &who)
		if who.Username != item.username {
			t.Fatalf("CLI Token owner changed after restart: %s", who.Username)
		}
		response = readOnlyClient.bearerCall(t, http.MethodGet, "/api/v1/cli/connect?selector="+item.resource+":ssh", nil, item.cli)
		if response.StatusCode != http.StatusOK {
			t.Fatalf("Resource authorization after restart: %d", response.StatusCode)
		}
		response.Body.Close()
	}
	var nodeWorkspace string
	if err := pool.QueryRow(ctx, `SELECT workspace_id::text FROM nodes WHERE id=$1`, userNode.ID).Scan(&nodeWorkspace); err != nil {
		t.Fatal(err)
	}
	if nodeWorkspace != user.WorkspaceID {
		t.Fatal("Agent reconnect changed Node Workspace")
	}
}
