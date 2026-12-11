package app

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestProtectedCLIGrantRequiresRequestSecretAndFreshDeviceProof(t *testing.T) {
	var public ed25519.PublicKey
	var submittedHash string
	var requestID = "11111111-1111-1111-1111-111111111111"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/cli/access-grants":
			var fields map[string]string
			if err := json.NewDecoder(r.Body).Decode(&fields); err != nil {
				t.Error(err)
			}
			if fields["resource_id"] != "22222222-2222-2222-2222-222222222222" || fields["service_id"] != "33333333-3333-3333-3333-333333333333" {
				t.Error("incorrect grant target")
			}
			key, err := base64.RawURLEncoding.DecodeString(fields["device_public_key"])
			if err != nil || len(key) != ed25519.PublicKeySize {
				t.Error("invalid device key")
			}
			public = key
			submittedHash = fields["secret_hash"]
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(map[string]any{"request_id": requestID, "verify_url": "https://console.example/#/cli-grant/" + requestID, "expires_at": time.Now().Add(time.Minute)})
		case "/api/v1/cli/access-grants/" + requestID:
			_ = json.NewEncoder(w).Encode(map[string]any{"approved": true, "expires_at": time.Now().Add(time.Minute)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := NewClient(Config{Server: server.URL, Token: strings.Repeat("x", 40)})
	var plan ConnectPlan
	plan.Component.ID = "22222222-2222-2222-2222-222222222222"
	plan.ServiceID = "33333333-3333-3333-3333-333333333333"
	grant, err := client.requestCLIGrant(context.Background(), plan, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if grant.ID != requestID || grant.Secret == "" {
		t.Fatalf("bad grant: %+v", grant)
	}
	if !public.Equal(grant.PrivateKey.Public()) {
		t.Fatal("approval key differs from proof key")
	}
	hash := sha256.Sum256([]byte(grant.Secret))
	if submittedHash != hex.EncodeToString(hash[:]) {
		t.Fatal("grant secret hash mismatch")
	}
	first, err := grant.proof(plan.ServiceID)
	if err != nil {
		t.Fatal(err)
	}
	second, err := grant.proof(plan.ServiceID)
	if err != nil {
		t.Fatal(err)
	}
	if first.Nonce == second.Nonce {
		t.Fatal("nonce reused")
	}
	signature, err := base64.RawURLEncoding.DecodeString(first.Signature)
	if err != nil || !ed25519.Verify(public, []byte(grant.ID+"\n"+plan.ServiceID+"\n"+first.Nonce), signature) {
		t.Fatal("device proof invalid")
	}
	if ed25519.Verify(public, []byte(grant.ID+"\n"+"different-service"+"\n"+first.Nonce), signature) {
		t.Fatal("proof crossed Service")
	}
}

func TestCLIWorkspaceHeaderIsScopedAndWorkspaceListCanRecoverStaleSelection(t *testing.T) {
	var resourceWorkspace string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/cli/workspaces":
			if r.Header.Get("X-Noderivo-Workspace") != "" {
				t.Error("Workspace list inherited a stale selection")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []map[string]string{{"id": "personal", "name": "Personal", "role": "owner"}, {"id": "shared", "name": "Shared", "role": "member"}}})
		case "/api/v1/cli/resources":
			resourceWorkspace = r.Header.Get("X-Noderivo-Workspace")
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := NewClient(Config{Server: server.URL, Token: strings.Repeat("x", 40), WorkspaceID: "shared"})
	items, err := client.Workspaces(context.Background())
	if err != nil || len(items.Items) != 2 {
		t.Fatalf("Workspaces: %d %v", len(items.Items), err)
	}
	if _, err := client.Resources(context.Background(), ""); err != nil {
		t.Fatal(err)
	}
	if resourceWorkspace != "shared" {
		t.Fatalf("Resource request Workspace = %q", resourceWorkspace)
	}
}
