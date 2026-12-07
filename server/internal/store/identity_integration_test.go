package store

import (
	"context"
	"testing"
	"time"

	"github.com/miaonex/noderivo/server/internal/database"
	"golang.org/x/crypto/bcrypt"
)

func TestBootstrapAdminPreservesOwnedCredentials(t *testing.T) {
	pool := newIntegrationDatabase(t)
	ctx := context.Background()
	if err := database.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte("original-password"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if err := BootstrapAdmin(ctx, pool, "admin", string(hash)); err != nil {
		t.Fatal(err)
	}
	const legacyHash = "legacy-token-hash-unchanged"
	var tokenID string
	expires := time.Now().Add(time.Hour).UTC()
	if err := pool.QueryRow(ctx, `INSERT INTO cli_tokens(name,token_hash,expires_at,user_id) SELECT 'legacy',$1,$2,id FROM users WHERE role='admin' RETURNING id::text`, legacyHash, expires).Scan(&tokenID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO admin_sessions(session_hash,csrf_hash,expires_at,user_id) SELECT 'legacy-session','csrf',$1,id FROM users WHERE role='admin'`, expires); err != nil {
		t.Fatal(err)
	}
	if err := BootstrapAdmin(ctx, pool, "renamed-env-admin", "replacement-hash"); err != nil {
		t.Fatal(err)
	}
	store := NewPostgres(pool)
	user, storedHash, err := store.AuthenticateUser(ctx, "admin")
	if err != nil || storedHash != string(hash) || user.Role != "admin" || user.WorkspaceID == "" {
		t.Fatalf("persisted admin changed or missing: user=%+v err=%v", user, err)
	}
	token, err := store.AuthenticateCLIToken(ctx, legacyHash)
	if err != nil || token.ID != tokenID || token.User.ID != user.ID {
		t.Fatalf("legacy token lost owner or identity: token=%+v err=%v", token, err)
	}
	session, err := store.GetSession(ctx, "legacy-session")
	if err != nil || session.User.ID != user.ID {
		t.Fatalf("legacy session lost owner: session=%+v err=%v", session, err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM cli_tokens WHERE id=$1 AND token_hash=$2 AND revoked_at IS NULL AND expires_at=$3`, tokenID, legacyHash, expires).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("legacy token metadata changed: rows=%d err=%v", rows, err)
	}
}
