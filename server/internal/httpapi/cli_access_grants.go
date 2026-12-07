package httpapi

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/miaonex/noderivo/server/internal/domain"
	"github.com/miaonex/noderivo/server/internal/store"
)

func (a *API) watchCLIGrant(grantID, sessionID, tokenID string) {
	gs, ok := a.store.(store.CLIAccessGrantStore)
	if !ok {
		a.tunnels.Close(sessionID, "grant_revoked")
		return
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		status, err := a.tunnels.Get(sessionID, tokenID)
		if err != nil || status.Status == "CLOSED" || status.Status == "FAILED" || status.Status == "EXPIRED" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		err = gs.ValidateCLIAccessGrant(ctx, grantID)
		cancel()
		if err != nil {
			a.tunnels.Close(sessionID, "grant_revoked")
			return
		}
	}
}

func (a *API) cliGrantStore(w http.ResponseWriter) (store.CLIAccessGrantStore, bool) {
	gs, ok := a.store.(store.CLIAccessGrantStore)
	if !ok {
		writeError(w, 503, "grant_unavailable", "CLI Access Grants are unavailable")
		return nil, false
	}
	return gs, true
}

func (a *API) createCLIGrantRequest(w http.ResponseWriter, r *http.Request) {
	gs, ok := a.cliGrantStore(w)
	if !ok {
		return
	}
	if a.consoleOrigin == "" {
		writeError(w, 503, "grant_unavailable", "Console Origin is unavailable")
		return
	}
	var input struct {
		ResourceID      string `json:"resource_id"`
		ServiceID       string `json:"service_id"`
		DevicePublicKey string `json:"device_public_key"`
		SecretHash      string `json:"secret_hash"`
	}
	if err := decodeJSONLimit(w, r, &input, 2048); err != nil {
		return
	}
	if !resourceIDPattern.MatchString(input.ResourceID) || !resourceIDPattern.MatchString(input.ServiceID) || len(input.SecretHash) != 64 {
		writeError(w, 400, "invalid_grant", "invalid Resource or secret hash")
		return
	}
	if _, err := hex.DecodeString(input.SecretHash); err != nil {
		writeError(w, 400, "invalid_grant", "invalid secret hash")
		return
	}
	publicKey, err := base64.RawURLEncoding.DecodeString(input.DevicePublicKey)
	if err != nil || len(publicKey) != ed25519.PublicKeySize {
		writeError(w, 400, "invalid_grant", "invalid device public key")
		return
	}
	token := r.Context().Value(cliTokenKey{}).(domain.CLIToken)
	grant, err := gs.CreateCLIAccessGrant(r.Context(), token.ID, currentUser(r).ID, input.ResourceID, input.ServiceID, publicKey, input.SecretHash)
	if errors.Is(err, store.ErrGrantLimit) {
		a.recordSecurityDenied(r, "grant_denied", "pending_limit")
		writeError(w, 429, "grant_rate", "too many pending CLI approvals")
		return
	}
	if handleStoreError(w, err) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 201, map[string]any{"request_id": grant.ID, "verify_url": a.consoleOrigin + "/#/cli-grant/" + grant.ID, "expires_at": grant.ExpiresAt})
}

func (a *API) getCLIGrantStatus(w http.ResponseWriter, r *http.Request) {
	gs, ok := a.cliGrantStore(w)
	if !ok {
		return
	}
	token := r.Context().Value(cliTokenKey{}).(domain.CLIToken)
	grant, err := gs.GetCLIAccessGrantForCLI(r.Context(), r.PathValue("id"), token.ID, currentUser(r).ID)
	if handleStoreError(w, err) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"approved": grant.Approved, "expires_at": grant.ExpiresAt})
}

func (a *API) getCLIGrantApproval(w http.ResponseWriter, r *http.Request) {
	gs, ok := a.cliGrantStore(w)
	if !ok {
		return
	}
	user := currentUser(r)
	grant, err := gs.GetCLIAccessGrantForBrowser(r.Context(), r.PathValue("id"), user.ID, user.WorkspaceID)
	if handleStoreError(w, err) {
		return
	}
	fingerprint := sha256.Sum256(grant.DevicePublicKey)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"request_id": grant.ID, "resource_id": grant.ResourceID, "resource_name": grant.ResourceName, "policy": grant.PolicyLevel, "device_fingerprint": hex.EncodeToString(fingerprint[:8]), "approved": grant.Approved, "expires_at": grant.ExpiresAt})
}

func (a *API) approveCLIGrant(w http.ResponseWriter, r *http.Request) {
	gs, ok := a.cliGrantStore(w)
	if !ok {
		return
	}
	user := currentUser(r)
	if _, err := gs.GetCLIAccessGrantForBrowser(r.Context(), r.PathValue("id"), user.ID, user.WorkspaceID); handleStoreError(w, err) {
		return
	}
	hash, session, err := a.consoleAuthSession(r)
	if err != nil {
		writeError(w, 401, "unauthorized", "login required")
		return
	}
	grant, err := gs.GetCLIAccessGrantForBrowser(r.Context(), r.PathValue("id"), user.ID, user.WorkspaceID)
	if handleStoreError(w, err) {
		return
	}
	if !accessPolicySatisfied(grant.PolicyLevel, session, time.Now()) {
		a.recordSecurityDenied(r, "grant_denied", "step_up_required")
		writeError(w, 403, "step_up_required", "Passkey verification required")
		return
	}
	approved, err := gs.ApproveCLIAccessGrant(r.Context(), grant.ID, user.ID, hash)
	if handleStoreError(w, err) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"approved": approved.Approved, "expires_at": approved.ExpiresAt})
}

type cliGrantProof struct{ GrantID, Secret, Nonce, Signature string }

func (a *API) verifyCLIGrant(w http.ResponseWriter, r *http.Request, serviceID string, proof cliGrantProof) (store.CLIAccessGrant, bool) {
	gs, ok := a.cliGrantStore(w)
	if !ok {
		return store.CLIAccessGrant{}, false
	}
	token := r.Context().Value(cliTokenKey{}).(domain.CLIToken)
	grant, err := gs.GetCLIAccessGrantForCLI(r.Context(), proof.GrantID, token.ID, currentUser(r).ID)
	if handleStoreError(w, err) {
		return store.CLIAccessGrant{}, false
	}
	if !grant.Approved || grant.ServiceID != serviceID || len(proof.Secret) < 32 || len(proof.Nonce) < 16 || len(proof.Nonce) > 128 || strings.ContainsAny(proof.Nonce, "\r\n") {
		a.recordSecurityDenied(r, "grant_denied", "binding_invalid")
		writeError(w, 403, "grant_invalid", "CLI Access Grant is invalid")
		return store.CLIAccessGrant{}, false
	}
	if subtle.ConstantTimeCompare([]byte(digest(proof.Secret)), []byte(grant.SecretHash)) != 1 {
		a.recordSecurityDenied(r, "grant_denied", "secret_invalid")
		writeError(w, 403, "grant_invalid", "CLI Access Grant is invalid")
		return store.CLIAccessGrant{}, false
	}
	signature, err := base64.RawURLEncoding.DecodeString(proof.Signature)
	if err != nil || len(signature) != ed25519.SignatureSize || !ed25519.Verify(ed25519.PublicKey(grant.DevicePublicKey), []byte(grant.ID+"\n"+serviceID+"\n"+proof.Nonce), signature) {
		a.recordSecurityDenied(r, "grant_denied", "device_proof_invalid")
		writeError(w, 403, "device_proof_invalid", "CLI device proof is invalid")
		return store.CLIAccessGrant{}, false
	}
	if err := gs.ConsumeCLIAccessGrantNonce(r.Context(), grant.ID, proof.Nonce, serviceID); err != nil {
		a.recordSecurityDenied(r, "grant_denied", "nonce_or_grant_invalid")
		writeError(w, 403, "grant_revoked", "CLI Access Grant expired or revoked")
		return store.CLIAccessGrant{}, false
	}
	return grant, true
}
