package database

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestResourceIdentityTransitionWorkspaceIsolation(t *testing.T) {
	pool := newMigrationTestDatabase(t)
	ctx := context.Background()
	if err := Migrate(ctx, pool, "admin", "migration-test-hash"); err != nil {
		t.Fatal(err)
	}
	var workspaceID string
	if err := pool.QueryRow(ctx, `INSERT INTO resource_identity_transitions
		(workspace_id, old_resource_id, new_resource_id, placement_id, node_id, reason)
		SELECT id, gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), gen_random_uuid(), 'test'
		FROM workspaces LIMIT 1 RETURNING workspace_id::text`).Scan(&workspaceID); err != nil {
		t.Fatal(err)
	}
	plainConfig := pool.Config()
	plainConfig.AfterConnect = nil
	plainPool, err := pgxpool.NewWithConfig(ctx, plainConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer plainPool.Close()
	var superuser bool
	if err := plainPool.QueryRow(ctx, `SELECT rolsuper FROM pg_roles WHERE rolname=current_user`).Scan(&superuser); err != nil || superuser {
		t.Fatalf("RLS test requires non-superuser role: superuser=%v, err=%v", superuser, err)
	}
	var visible int
	if err := plainPool.QueryRow(ctx, `SELECT count(*) FROM resource_identity_transitions`).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("unscoped transition visible: count=%d, err=%v", visible, err)
	}
	// Use a transaction to pin the scoped setting to one connection.
	scopeTx, err := plainPool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer scopeTx.Rollback(ctx)
	if _, err := scopeTx.Exec(ctx, `SELECT set_config('noderivo.workspace_id',$1,true)`, workspaceID); err != nil {
		t.Fatal(err)
	}
	if err := scopeTx.QueryRow(ctx, `SELECT count(*) FROM resource_identity_transitions`).Scan(&visible); err != nil || visible != 1 {
		t.Fatalf("owner cannot see transition: count=%d, err=%v", visible, err)
	}
	if _, err := scopeTx.Exec(ctx, `SELECT set_config('noderivo.workspace_id','00000000-0000-0000-0000-000000000001',true)`); err != nil {
		t.Fatal(err)
	}
	if err := scopeTx.QueryRow(ctx, `SELECT count(*) FROM resource_identity_transitions`).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("other Workspace can see transition: count=%d, err=%v", visible, err)
	}
}

func newMigrationTestDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	rawURL := strings.TrimSpace(os.Getenv("NODERIVO_TEST_DATABASE_URL"))
	if rawURL == "" {
		t.Skip("set NODERIVO_TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, rawURL)
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.Ping(ctx); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	databaseName := fmt.Sprintf("noderivo_migration_test_%d", time.Now().UnixNano())
	identifier := pgx.Identifier{databaseName}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+identifier); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	config, err := pgxpool.ParseConfig(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	config.ConnConfig.Database = databaseName
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, `SELECT set_config('nodedeck.system','true',false),set_config('noderivo.system','true',false)`)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		_, _ = admin.Exec(cleanupCtx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname=$1 AND pid<>pg_backend_pid()`, databaseName)
		_, _ = admin.Exec(cleanupCtx, "DROP DATABASE IF EXISTS "+identifier)
		admin.Close()
	})
	return pool
}
