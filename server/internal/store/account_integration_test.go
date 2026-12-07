package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/miaonex/noderivo/server/internal/database"
	"golang.org/x/crypto/bcrypt"
)

func TestAccountLifecycleRevokesCredentials(t *testing.T) {
	pool := newIntegrationDatabase(t)
	ctx := context.Background()
	adminHash, _ := bcrypt.GenerateFromPassword([]byte("admin-original-password"), bcrypt.MinCost)
	if err := database.Migrate(ctx, pool, "admin", string(adminHash)); err != nil {
		t.Fatal(err)
	}
	st := NewPostgres(pool)
	userHash, _ := bcrypt.GenerateFromPassword([]byte("user-original-password"), bcrypt.MinCost)
	user, err := st.CreateUser(ctx, "亚娟", "yajuan@example.com", string(userHash))
	if err != nil || user.WorkspaceID == "" || user.Role != "user" || user.Email != "yajuan@example.com" {
		t.Fatalf("create personal account: %+v %v", user, err)
	}
	if _, err := st.CreateUser(ctx, "other", "YAJUAN@example.com", string(userHash)); err == nil {
		t.Fatal("duplicate contact email accepted")
	}
	user, err = st.SetUserEmail(ctx, user.ID, "updated@example.com")
	if err != nil || user.Email != "updated@example.com" {
		t.Fatalf("admin-managed email update: %+v %v", user, err)
	}
	if _, _, err := st.AuthenticateUser(ctx, "亚娟"); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(ctx, "user-session", "csrf", user.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateCLIToken(ctx, "user-cli", "user-token-hash", user.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	admin, _, err := st.AuthenticateUser(ctx, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetUserStatus(ctx, user.ID, "disabled"); !errors.Is(err, ErrWorkspaceConflict) {
		t.Fatal("owner disable", err)
	}
	if _, err := st.FreezeWorkspaceOwner(ctx, admin.ID, user.ID, "account lifecycle test"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.AuthenticateUser(ctx, "亚娟"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled login accepted: %v", err)
	}
	if _, err := st.GetSession(ctx, "user-session"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled Session accepted: %v", err)
	}
	if _, err := st.AuthenticateCLIToken(ctx, "user-token-hash"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled CLI Token accepted: %v", err)
	}
	if _, err := st.SetUserStatus(ctx, user.ID, "active"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AuthenticateCLIToken(ctx, "user-token-hash"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old CLI Token revived: %v", err)
	}
	newHash, _ := bcrypt.GenerateFromPassword([]byte("user-reset-password"), bcrypt.MinCost)
	if _, err := st.ResetUserPassword(ctx, user.ID, string(newHash)); err != nil {
		t.Fatal(err)
	}
	_, persisted, err := st.AuthenticateUser(ctx, "亚娟")
	if err != nil || bcrypt.CompareHashAndPassword([]byte(persisted), []byte("user-reset-password")) != nil {
		t.Fatalf("reset password not persisted: %v", err)
	}
	if err := st.ChangePassword(ctx, user.ID, "wrong-password", string(userHash)); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong current password accepted: %v", err)
	}
	if err := st.ChangePassword(ctx, user.ID, "user-reset-password", string(userHash)); err != nil {
		t.Fatal(err)
	}
	_, persisted, err = st.AuthenticateUser(ctx, "亚娟")
	if err != nil || bcrypt.CompareHashAndPassword([]byte(persisted), []byte("user-original-password")) != nil {
		t.Fatalf("self password change failed: %v", err)
	}
	var adminID string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM users WHERE role='admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetUserStatus(ctx, adminID, "disabled"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("sole admin disabled: %v", err)
	}
	if _, err := st.ResetUserPassword(ctx, adminID, string(newHash)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("sole admin reset by user management: %v", err)
	}
}
