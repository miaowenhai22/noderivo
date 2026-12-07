package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/miaonex/noderivo/server/internal/database"
	"golang.org/x/crypto/bcrypt"
)

func TestAdminRecoveryEmailAndHostReset(t *testing.T) {
	pool := newIntegrationDatabase(t)
	ctx := context.Background()
	const password = "test-admin-password"
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err = database.Migrate(ctx, pool, "operator", string(hash)); err != nil {
		t.Fatal(err)
	}
	st := NewPostgres(pool)
	u, _, err := st.AuthenticateUser(ctx, "operator")
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.CreateUser(ctx, "regular", "", string(hash))
	if err != nil {
		t.Fatal(err)
	}
	issue := func(email, token string) {
		t.Helper()
		if err := st.IssueRecoveryBinding(ctx, u.ID, email, password, token, "ip", email); err != nil {
			t.Fatal(err)
		}
	}
	confirm := func(token string) {
		t.Helper()
		if err := st.ConfirmRecoveryBinding(ctx, u.ID, token); err != nil {
			t.Fatal(err)
		}
	}
	const old = "old@example.test"
	const next = "new@example.test"
	if err := st.IssueRecoveryBinding(ctx, u.ID, old, "wrong", "bad", "ip", old); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal(err)
	}
	issue(old, "first")
	issue(old, "second")
	if err := st.ConfirmRecoveryBinding(ctx, u.ID, "first"); !errors.Is(err, ErrNotFound) {
		t.Fatal("superseded", err)
	}
	if err := st.ConfirmRecoveryBinding(ctx, other.ID, "second"); !errors.Is(err, ErrNotFound) {
		t.Fatal("cross-user", err)
	}
	confirm("second")
	issue(next, "third")
	if email, err := st.RecoveryEmail(ctx, u.ID); email != old || err != nil {
		t.Fatal("pending change", email, err)
	}
	if err := st.IssueAccountLink(ctx, "reset", old, "stale", "ip", old); err != nil {
		t.Fatal(err)
	}
	confirm("third")
	if _, err := st.CompleteAccountLink(ctx, "reset", "stale", "", "stale-hash"); !errors.Is(err, ErrNotFound) {
		t.Fatal("old email reset", err)
	}
	if err := st.IssueAccountLink(ctx, "reset", next, "valid", "ip", next); err != nil {
		t.Fatal(err)
	}
	if user, err := st.CompleteAccountLink(ctx, "reset", "valid", "", "mail-reset"); user != u.ID || err != nil {
		t.Fatal("admin mail reset", err)
	}
	if err := st.IssueAccountLink(ctx, "reset", next, "invalidate", "ip", next); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateCLIToken(ctx, "client", "active-token", u.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := st.RecoverAdminPassword(ctx, "regular", "changed"); !errors.Is(err, ErrNotFound) {
		t.Fatal("ordinary target", err)
	}
	if err := st.RecoverAdminPassword(ctx, "operator", "host-reset"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AuthenticateCLIToken(ctx, "active-token"); !errors.Is(err, ErrNotFound) {
		t.Fatal("live token", err)
	}
	if _, err := st.CompleteAccountLink(ctx, "reset", "invalidate", "", "stale-hash"); !errors.Is(err, ErrNotFound) {
		t.Fatal("live reset link", err)
	}
	user, gotHash, err := st.AuthenticateUser(ctx, "operator")
	if err != nil || user.ID != u.ID || user.WorkspaceID != u.WorkspaceID || gotHash != "host-reset" {
		t.Fatal("host reset", err)
	}
	// A login that verified the previous password before recovery must not issue a fresh credential.
	if err := st.CreateSession(ctx, "late", "csrf", u.ID, time.Now().Add(time.Hour), "mail-reset"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal("stale console login", err)
	}
	if _, err := st.CreateCLIToken(ctx, "late", "late", u.ID, time.Now().Add(time.Hour), "mail-reset"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal("stale CLI login", err)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM access_security_audits WHERE user_id=$1 AND event_type='recovery_completed'`, u.ID).Scan(&count); err != nil || count != 2 {
		t.Fatal("audit", count, err)
	}
}
