package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"golang.org/x/crypto/bcrypt"

	"github.com/miaonex/noderivo/server/internal/domain"
	"github.com/miaonex/noderivo/server/internal/store"
)

const passkeyChallengeTTL = 5 * time.Minute
const passkeyManagementFreshness = 5 * time.Minute

type passkeyUser struct {
	user        domain.User
	credentials []webauthn.Credential
}

func (u passkeyUser) WebAuthnID() []byte                         { return []byte(u.user.ID) }
func (u passkeyUser) WebAuthnName() string                       { return u.user.Username }
func (u passkeyUser) WebAuthnDisplayName() string                { return u.user.Username }
func (u passkeyUser) WebAuthnCredentials() []webauthn.Credential { return u.credentials }

type passkeyCeremony struct {
	Name    string               `json:"name,omitempty"`
	Session webauthn.SessionData `json:"session"`
}

func (a *API) passkeyStore(w http.ResponseWriter) (store.PasskeyStore, bool) {
	ps, ok := a.store.(store.PasskeyStore)
	if !ok || a.passkeys == nil {
		writeError(w, http.StatusServiceUnavailable, "passkey_unavailable", "Passkey authentication is unavailable")
		return nil, false
	}
	return ps, true
}

func (a *API) recordSecurityDenied(r *http.Request, event, reason string) {
	if audits, ok := a.store.(store.AccessSecurityAuditStore); ok {
		user := currentUser(r)
		if err := audits.RecordAccessSecurityDenial(r.Context(), user.ID, user.WorkspaceID, event, reason); err != nil {
			a.logger.Warn("Access security denial audit failed", "event", event, "reason", reason, "error", err)
		}
	}
}

func (a *API) consoleAuthSession(r *http.Request) (string, domain.Session, error) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return "", domain.Session{}, err
	}
	hash := digest(c.Value)
	s, err := a.store.GetSession(r.Context(), hash)
	if err != nil || s.User.ID != currentUser(r).ID {
		return "", domain.Session{}, errors.New("session unavailable")
	}
	return hash, s, nil
}

func (a *API) passkeyUser(ctx context.Context, ps store.PasskeyStore, user domain.User) (passkeyUser, []store.PasskeyRecord, error) {
	records, err := ps.ListPasskeys(ctx, user.ID)
	if err != nil {
		return passkeyUser{}, nil, err
	}
	u := passkeyUser{user: user, credentials: make([]webauthn.Credential, 0, len(records))}
	for _, record := range records {
		u.credentials = append(u.credentials, record.Credential)
	}
	return u, records, nil
}

func recentPasskey(session domain.Session) bool {
	return passkeyFreshAt(session, time.Now(), passkeyManagementFreshness)
}

func (a *API) listPasskeys(w http.ResponseWriter, r *http.Request) {
	ps, ok := a.passkeyStore(w)
	if !ok {
		return
	}
	records, err := ps.ListPasskeys(r.Context(), currentUser(r).ID)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	type item struct {
		ID         string     `json:"id"`
		Name       string     `json:"name"`
		CreatedAt  time.Time  `json:"created_at"`
		LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	}
	out := make([]item, 0, len(records))
	for _, record := range records {
		out = append(out, item{base64.RawURLEncoding.EncodeToString(record.ID), record.Name, record.CreatedAt, record.LastUsedAt})
	}
	writeJSON(w, 200, map[string]any{"items": out})
}

func (a *API) beginPasskeyRegistration(w http.ResponseWriter, r *http.Request) {
	ps, ok := a.passkeyStore(w)
	if !ok {
		return
	}
	var input struct {
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	if err := decodeJSONLimit(w, r, &input, 2048); err != nil {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if len(input.Name) < 1 || len(input.Name) > 100 || input.Password == "" {
		writeError(w, 400, "invalid_passkey", "Passkey name and password are required")
		return
	}
	if !a.limiter.allow(a.clientIPs.Resolve(r), time.Now()) {
		writeError(w, 429, "too_many_attempts", "retry later")
		return
	}
	user := currentUser(r)
	_, hash, err := a.store.AuthenticateUser(r.Context(), user.Username)
	if err != nil || bcrypt.CompareHashAndPassword([]byte(hash), []byte(input.Password)) != nil {
		a.recordSecurityDenied(r, "passkey_registration_denied", "password_invalid")
		writeError(w, 401, "invalid_credentials", "password verification failed")
		return
	}
	sessionHash, session, err := a.consoleAuthSession(r)
	if err != nil {
		writeError(w, 401, "unauthorized", "login required")
		return
	}
	u, records, err := a.passkeyUser(r.Context(), ps, user)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if len(records) > 0 && !recentPasskey(session) {
		writeError(w, 403, "step_up_required", "verify an existing Passkey before adding another")
		return
	}
	options, ceremony, err := a.passkeys.BeginRegistration(u, webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{UserVerification: protocol.VerificationRequired}))
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	challengeID, err := ps.CreatePasskeyChallenge(r.Context(), user.ID, sessionHash, "register", passkeyCeremony{Name: input.Name, Session: *ceremony}, time.Now().Add(passkeyChallengeTTL))
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"challenge_id": challengeID, "options": options})
}

func (a *API) finishPasskeyRegistration(w http.ResponseWriter, r *http.Request) {
	ps, ok := a.passkeyStore(w)
	if !ok {
		return
	}
	sessionHash, _, err := a.consoleAuthSession(r)
	if err != nil {
		writeError(w, 401, "unauthorized", "login required")
		return
	}
	user := currentUser(r)
	data, err := ps.ConsumePasskeyChallenge(r.Context(), r.PathValue("challenge_id"), user.ID, sessionHash, "register")
	if err != nil {
		writeError(w, 400, "challenge_invalid", "Passkey challenge expired or was already used")
		return
	}
	var ceremony passkeyCeremony
	if err := json.Unmarshal(data, &ceremony); err != nil {
		a.internalError(w, r, err)
		return
	}
	u, _, err := a.passkeyUser(r.Context(), ps, user)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if len(u.credentials) > 0 {
		_, current, err := a.consoleAuthSession(r)
		if err != nil || !recentPasskey(current) {
			writeError(w, 403, "step_up_required", "verify an existing Passkey before adding another")
			return
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	credential, err := a.passkeys.FinishRegistration(u, ceremony.Session, r)
	if err != nil {
		writeError(w, 400, "passkey_verification_failed", "Passkey verification failed")
		return
	}
	if !credential.Flags.UserVerified {
		writeError(w, 400, "user_verification_required", "Passkey must verify the user")
		return
	}
	recoveryCodes, err := ps.SavePasskey(r.Context(), user.ID, sessionHash, ceremony.Name, *credential)
	if errors.Is(err, store.ErrPasskeyStepUpRequired) {
		writeError(w, 403, "step_up_required", "verify an existing Passkey before adding another")
		return
	}
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 201, map[string]any{"id": base64.RawURLEncoding.EncodeToString(credential.ID), "name": ceremony.Name, "recovery_codes": recoveryCodes})
}

func (a *API) recoverPasskeys(w http.ResponseWriter, r *http.Request) {
	ps, ok := a.passkeyStore(w)
	if !ok {
		return
	}
	var input struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if err := decodeJSONLimit(w, r, &input, 2048); err != nil {
		return
	}
	if !a.limiter.allow(a.clientIPs.Resolve(r), time.Now()) {
		writeError(w, 429, "too_many_attempts", "retry later")
		return
	}
	user := currentUser(r)
	_, hash, err := a.store.AuthenticateUser(r.Context(), user.Username)
	if err != nil || bcrypt.CompareHashAndPassword([]byte(hash), []byte(input.Password)) != nil {
		a.recordSecurityDenied(r, "recovery_started", "password_invalid")
		writeError(w, 401, "invalid_credentials", "password verification failed")
		return
	}
	if err := ps.RecoverPasskeys(r.Context(), user.ID, input.Code); err != nil {
		a.recordSecurityDenied(r, "recovery_started", "code_invalid")
		writeError(w, 403, "recovery_failed", "recovery code invalid or already used")
		return
	}
	a.access.revokeUser(user.ID)
	a.tunnels.CloseUser(user.ID, "passkey_revoked")
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) beginPasskeyStepUp(w http.ResponseWriter, r *http.Request) {
	ps, ok := a.passkeyStore(w)
	if !ok {
		return
	}
	if r.ContentLength > 0 {
		writeError(w, 400, "invalid_request", "no request body is accepted")
		return
	}
	sessionHash, _, err := a.consoleAuthSession(r)
	if err != nil {
		writeError(w, 401, "unauthorized", "login required")
		return
	}
	user := currentUser(r)
	u, _, err := a.passkeyUser(r.Context(), ps, user)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	if len(u.credentials) == 0 {
		writeError(w, 409, "passkey_required", "register a Passkey first")
		return
	}
	if !a.limiter.allow(a.clientIPs.Resolve(r), time.Now()) {
		writeError(w, 429, "too_many_attempts", "retry later")
		return
	}
	options, ceremony, err := a.passkeys.BeginLogin(u, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	challengeID, err := ps.CreatePasskeyChallenge(r.Context(), user.ID, sessionHash, "step_up", passkeyCeremony{Session: *ceremony}, time.Now().Add(passkeyChallengeTTL))
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"challenge_id": challengeID, "options": options})
}

func (a *API) finishPasskeyStepUp(w http.ResponseWriter, r *http.Request) {
	ps, ok := a.passkeyStore(w)
	if !ok {
		return
	}
	sessionHash, _, err := a.consoleAuthSession(r)
	if err != nil {
		writeError(w, 401, "unauthorized", "login required")
		return
	}
	user := currentUser(r)
	data, err := ps.ConsumePasskeyChallenge(r.Context(), r.PathValue("challenge_id"), user.ID, sessionHash, "step_up")
	if err != nil {
		a.recordSecurityDenied(r, "step_up_denied", "challenge_invalid")
		writeError(w, 400, "challenge_invalid", "Passkey challenge expired or was already used")
		return
	}
	var ceremony passkeyCeremony
	if err := json.Unmarshal(data, &ceremony); err != nil {
		a.internalError(w, r, err)
		return
	}
	u, _, err := a.passkeyUser(r.Context(), ps, user)
	if err != nil {
		a.internalError(w, r, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	credential, err := a.passkeys.FinishLogin(u, ceremony.Session, r)
	if err != nil {
		a.recordSecurityDenied(r, "step_up_denied", "assertion_invalid")
		writeError(w, 403, "passkey_verification_failed", "Passkey verification failed")
		return
	}
	if !credential.Flags.UserVerified {
		a.recordSecurityDenied(r, "step_up_denied", "user_verification_missing")
		writeError(w, 403, "user_verification_required", "Passkey must verify the user")
		return
	}
	if credential.Authenticator.CloneWarning {
		a.recordSecurityDenied(r, "step_up_denied", "counter_invalid")
		writeError(w, 403, "passkey_counter_invalid", "Passkey counter validation failed")
		return
	}
	if err := ps.UpdatePasskey(r.Context(), user.ID, *credential); err != nil {
		a.recordSecurityDenied(r, "step_up_denied", "credential_revoked")
		writeError(w, 403, "passkey_revoked", "Passkey no longer active")
		return
	}
	if err := ps.MarkPasskeyStepUp(r.Context(), sessionHash, user.ID, credential.ID); err != nil {
		a.internalError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"verified": true, "factor": "webauthn_uv"})
}

func (a *API) revokePasskey(w http.ResponseWriter, r *http.Request) {
	ps, ok := a.passkeyStore(w)
	if !ok {
		return
	}
	_, session, err := a.consoleAuthSession(r)
	if err != nil {
		writeError(w, 401, "unauthorized", "login required")
		return
	}
	if !recentPasskey(session) {
		writeError(w, 403, "step_up_required", "verify a Passkey before revoking one")
		return
	}
	id, err := base64.RawURLEncoding.DecodeString(r.PathValue("id"))
	if err != nil || len(id) == 0 || len(id) > 1024 {
		writeError(w, 400, "invalid_passkey", "invalid Passkey ID")
		return
	}
	if err := ps.RevokePasskey(r.Context(), currentUser(r).ID, id); errors.Is(err, store.ErrLastPasskey) {
		writeError(w, 409, "last_passkey", "add another Passkey before revoking the last one")
		return
	} else if handleStoreError(w, err) {
		return
	}
	a.access.revokeUser(currentUser(r).ID)
	a.tunnels.CloseUser(currentUser(r).ID, "passkey_revoked")
	w.WriteHeader(204)
}
