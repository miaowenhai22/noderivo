package httpapi

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/miaonex/noderivo/server/internal/database"
	"github.com/miaonex/noderivo/server/internal/domain"
	"github.com/miaonex/noderivo/server/internal/id"
	"github.com/miaonex/noderivo/server/internal/store"
	"golang.org/x/crypto/bcrypt"
)

func TestProtectedCLIGrantRealAgentRelayAndConsoleLogout(t *testing.T) {
	pool := newMultiuserTestDatabase(t)
	ctx := context.Background()
	password := "isolated-cli-grant-password"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(ctx, pool, "admin", string(hash)); err != nil {
		t.Fatal(err)
	}
	st := store.NewPostgres(pool)
	admin, _, err := st.AuthenticateUser(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	scope := store.WithWorkspace(ctx, admin.WorkspaceID)
	node, err := st.CreateNode(scope, domain.NodeInput{Name: "grant-agent", Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	agentToken, err := id.Token(32)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReplaceNodeToken(scope, node.ID, digest(agentToken)); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { defer conn.Close(); _, _ = io.Copy(conn, conn) }()
		}
	}()
	port := listener.Addr().(*net.TCPAddr).Port
	service, err := st.CreateService(scope, domain.ServiceInput{NodeID: node.ID, Name: "grant-echo", Slug: "grant-echo", Type: "postgres", Status: "RUNNING", RuntimeType: "systemd", EndpointType: "host", EndpointHost: "127.0.0.1", EndpointPort: port})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE components SET managed_at=now() WHERE id=$1`, service.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetResourceAccessPolicy(scope, service.ID, admin.ID, "protected"); err != nil {
		t.Fatal(err)
	}
	api := New(st, slog.New(slog.NewTextHandler(io.Discard, nil)), "admin", string(hash), time.Hour, false)
	if err := api.SetAccessConfig("https://localhost:8443", "access.localhost"); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler())
	defer server.Close()
	stopAgent := startSpikeAgent(t, server.URL, agentToken)
	defer stopAgent()
	for deadline := time.Now().Add(5 * time.Second); !api.tunnels.AgentOnline(node.ID); {
		if time.Now().After(deadline) {
			t.Fatal("Agent failed to connect")
		}
		time.Sleep(10 * time.Millisecond)
	}
	console := newTestClient(api.Handler())
	response := console.call(t, http.MethodPost, "/api/v1/auth/login", map[string]string{"username": "admin", "password": password}, "")
	if response.StatusCode != http.StatusOK {
		t.Fatalf("Console login: %d", response.StatusCode)
	}
	response.Body.Close()
	csrf := console.cookie(t, csrfCookie)
	consoleHash := digest(console.cookie(t, sessionCookie))
	credential := webauthn.Credential{ID: []byte("isolated-agent-grant-passkey"), PublicKey: []byte("isolated-public-key")}
	if _, err := st.SavePasskey(ctx, admin.ID, consoleHash, "test Passkey", credential); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkPasskeyStepUp(ctx, consoleHash, admin.ID, credential.ID); err != nil {
		t.Fatal(err)
	}
	markedSession, err := st.GetSession(ctx, consoleHash)
	if err != nil || !accessPolicySatisfied("protected", markedSession, time.Now()) {
		factor := ""
		if markedSession.StepUpFactor != nil {
			factor = *markedSession.StepUpFactor
		}
		t.Fatalf("Passkey Step-up not active: factor=%q at=%v now=%v err=%v", factor, markedSession.StepUpAt, time.Now(), err)
	}
	cli := newTestClient(api.Handler())
	response = cli.call(t, http.MethodPost, "/api/v1/cli/login", map[string]string{"username": "admin", "password": password, "name": "grant-test-cli"}, "")
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("CLI login: %d", response.StatusCode)
	}
	var login struct {
		Token string `json:"token"`
	}
	decode(t, response, &login)
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := id.Token(32)
	if err != nil {
		t.Fatal(err)
	}
	secretHash := sha256.Sum256([]byte(secret))
	response = cli.bearerCall(t, http.MethodPost, "/api/v1/cli/access-grants", map[string]string{
		"resource_id": service.ID, "service_id": service.ID,
		"device_public_key": base64.RawURLEncoding.EncodeToString(publicKey), "secret_hash": hex.EncodeToString(secretHash[:]),
	}, login.Token)
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("create CLI Grant: %d", response.StatusCode)
	}
	var request struct {
		RequestID string `json:"request_id"`
	}
	decode(t, response, &request)
	response = console.call(t, http.MethodPost, "/api/v1/access-grants/"+request.RequestID+"/approve", nil, csrf)
	if response.StatusCode != http.StatusOK {
		var failure struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		decode(t, response, &failure)
		t.Fatalf("approve CLI Grant: %d %+v", response.StatusCode, failure)
	}
	response.Body.Close()
	nonce, err := id.Token(24)
	if err != nil {
		t.Fatal(err)
	}
	signature := ed25519.Sign(privateKey, []byte(request.RequestID+"\n"+service.ID+"\n"+nonce))
	createSession := func(nonce, signature string) *http.Response {
		return cli.bearerCall(t, http.MethodPost, "/api/tunnel-sessions", map[string]any{
			"service_id": service.ID, "local_port": 31000, "client_version": "grant-integration-test",
			"grant_id": request.RequestID, "grant_secret": secret, "device_nonce": nonce, "device_signature": signature,
		}, login.Token)
	}
	response = createSession(nonce, base64.RawURLEncoding.EncodeToString(signature))
	if response.StatusCode != http.StatusCreated {
		t.Fatalf("protected Tunnel create: %d", response.StatusCode)
	}
	var created struct {
		SessionID string `json:"session_id"`
		RelayURL  string `json:"relay_url"`
		Ticket    string `json:"ticket"`
	}
	decode(t, response, &created)
	relayURL, err := url.Parse("ws" + strings.TrimPrefix(server.URL, "http") + created.RelayURL)
	if err != nil {
		t.Fatal(err)
	}
	query := relayURL.Query()
	query.Set("session_id", created.SessionID)
	relayURL.RawQuery = query.Encode()
	connection, _, err := websocket.Dial(ctx, relayURL.String(), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + created.Ticket}}})
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close(websocket.StatusNormalClosure, "test done")
	stream := websocket.NetConn(ctx, connection, websocket.MessageBinary)
	defer stream.Close()
	if err := stream.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Write([]byte("protected relay")); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, len("protected relay"))
	if _, err := io.ReadFull(stream, buffer); err != nil || string(buffer) != "protected relay" {
		t.Fatalf("Agent Relay echo: %q %v", buffer, err)
	}
	response = console.call(t, http.MethodPost, "/api/v1/auth/logout", nil, csrf)
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("Console logout: %d", response.StatusCode)
	}
	response.Body.Close()
	if _, err := stream.Read(make([]byte, 1)); err == nil {
		t.Fatal("Relay stayed open after Console logout")
	}
	cliToken, err := st.AuthenticateCLIToken(ctx, digest(login.Token))
	if err != nil {
		t.Fatal(err)
	}
	status, err := api.tunnels.Get(created.SessionID, cliToken.ID)
	if err != nil || status.Status != "CLOSED" {
		t.Fatalf("Relay status after logout: %+v %v", status, err)
	}
	newNonce, err := id.Token(24)
	if err != nil {
		t.Fatal(err)
	}
	newSignature := ed25519.Sign(privateKey, []byte(request.RequestID+"\n"+service.ID+"\n"+newNonce))
	response = createSession(newNonce, base64.RawURLEncoding.EncodeToString(newSignature))
	if response.StatusCode == http.StatusCreated {
		t.Fatal("new Tunnel accepted after Console logout")
	}
	response.Body.Close()
}
