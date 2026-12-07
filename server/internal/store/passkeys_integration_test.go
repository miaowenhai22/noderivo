package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/miaonex/noderivo/server/internal/database"
)

func TestPasskeyChallengeOwnershipReplayAndRevocationPostgres17(t *testing.T) {
	pool := newIntegrationDatabase(t)
	ctx := context.Background()
	if err := database.Migrate(ctx, pool, "admin", "test-hash"); err != nil {
		t.Fatal(err)
	}
	var owner, other string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM users WHERE role='admin'`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO users(username,password_hash,role) VALUES('other-passkey-user','test-hash','user') RETURNING id::text`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	st := NewPostgres(pool)
	if err := st.CreateSession(ctx, "owner-session", "csrf", owner, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	challenge, err := st.CreatePasskeyChallenge(ctx, owner, "owner-session", "step_up", map[string]string{"challenge": "test"}, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ConsumePasskeyChallenge(ctx, challenge, other, "owner-session", "step_up"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user challenge accepted: %v", err)
	}
	if _, err := st.ConsumePasskeyChallenge(ctx, challenge, owner, "owner-session", "register"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-purpose challenge accepted: %v", err)
	}
	if _, err := st.ConsumePasskeyChallenge(ctx, challenge, owner, "owner-session", "step_up"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ConsumePasskeyChallenge(ctx, challenge, owner, "owner-session", "step_up"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("challenge replay accepted: %v", err)
	}
	credential := webauthn.Credential{ID: []byte("credential-1"), PublicKey: []byte("public-key")}
	codes, err := st.SavePasskey(ctx, owner, "owner-session", "laptop", credential)
	if err != nil || len(codes) != 10 {
		t.Fatal(err)
	}
	if err := st.UpdatePasskey(ctx, owner, credential); err != nil {
		t.Fatalf("zero-counter Passkey: %v", err)
	}
	credential.Authenticator.SignCount = 1
	if err := st.UpdatePasskey(ctx, owner, credential); err != nil {
		t.Fatalf("counter advanced: %v", err)
	}
	if err := st.UpdatePasskey(ctx, owner, credential); !errors.Is(err, ErrNotFound) {
		t.Fatalf("counter replay accepted: %v", err)
	}
	if err := st.RevokePasskey(ctx, owner, credential.ID); !errors.Is(err, ErrLastPasskey) {
		t.Fatalf("last Passkey revoked: %v", err)
	}
	if _, err := st.SavePasskey(ctx, owner, "owner-session", "backup", webauthn.Credential{ID: []byte("credential-2"), PublicKey: []byte("public-key-2")}); !errors.Is(err, ErrPasskeyStepUpRequired) {
		t.Fatalf("second Passkey added without step-up: %v", err)
	}
	if err := st.MarkPasskeyStepUp(ctx, "owner-session", owner, credential.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SavePasskey(ctx, owner, "owner-session", "backup", webauthn.Credential{ID: []byte("credential-2"), PublicKey: []byte("public-key-2")}); err != nil {
		t.Fatal(err)
	}
	if records, err := st.ListPasskeys(ctx, other); err != nil || len(records) != 0 {
		t.Fatalf("cross-user Passkey leak: %d %v", len(records), err)
	}
	if err := st.MarkPasskeyStepUp(ctx, "owner-session", owner, credential.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.RevokePasskey(ctx, owner, credential.ID); err != nil {
		t.Fatal(err)
	}
	session, err := st.GetSession(ctx, "owner-session")
	if err != nil || session.StepUpAt != nil {
		t.Fatalf("revocation left step-up active: %+v %v", session, err)
	}
	if err := st.UpdatePasskey(ctx, owner, credential); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked credential updated: %v", err)
	}
	if err := st.RecoverPasskeys(ctx, other, codes[0]); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user recovery: %v", err)
	}
	if err := st.RecoverPasskeys(ctx, owner, codes[0]); err != nil {
		t.Fatalf("recover with code: %v", err)
	}
	if err := st.RecoverPasskeys(ctx, owner, codes[0]); !errors.Is(err, ErrNotFound) {
		t.Fatalf("recovery replay: %v", err)
	}
	if keys, err := st.ListPasskeys(ctx, owner); err != nil || len(keys) != 0 {
		t.Fatalf("recovery did not revoke all Passkeys: %d %v", len(keys), err)
	}
	if newCodes, err := st.SavePasskey(ctx, owner, "owner-session", "replacement", webauthn.Credential{ID: []byte("credential-3"), PublicKey: []byte("public-key-3")}); err != nil || len(newCodes) != 10 {
		t.Fatalf("re-enrollment: %d %v", len(newCodes), err)
	}
}
