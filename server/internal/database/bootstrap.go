package database

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// BootstrapAdmin creates the initial identity and workspace together.
func BootstrapAdmin(ctx context.Context, pool *pgxpool.Pool, username, passwordHash string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := bootstrapAdmin(ctx, tx, username, passwordHash); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func bootstrapAdmin(ctx context.Context, tx pgx.Tx, username, passwordHash string) error {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(71022601)"); err != nil {
		return err
	}
	var exists bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM users WHERE role='admin')").Scan(&exists); err != nil || exists {
		return err
	}
	if username == "" || passwordHash == "" {
		return fmt.Errorf("admin bootstrap credentials are required")
	}
	var id string
	if err := tx.QueryRow(ctx, "INSERT INTO users(username,password_hash,role) VALUES($1,$2,'admin') RETURNING id::text", username, passwordHash).Scan(&id); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `WITH initial AS (
        INSERT INTO workspaces(owner_user_id,name,never_used) VALUES ($1,'Personal',false) RETURNING id
    ) UPDATE users SET last_workspace_id=initial.id FROM initial WHERE users.id=$1`, id)
	return err
}
