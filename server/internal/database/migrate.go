package database

import (
	"context"
	"embed"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema/*.sql
var schema embed.FS

// The development distribution also embeds the pre-v1 migrations.
var upgradeLegacy func(context.Context, *pgxpool.Conn, ...string) error

const initialVersion = "v1/001_initial.sql"

func Migrate(ctx context.Context, pool *pgxpool.Pool, adminCredentials ...string) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	// Serialize detection, legacy upgrades and the handover to the v1 ledger.
	if _, err = conn.Exec(ctx, "SELECT pg_advisory_lock(71022602)"); err != nil {
		return err
	}
	defer func() {
		if _, err := conn.Exec(ctx, "SELECT pg_advisory_unlock(71022602)"); err != nil {
			_ = conn.Conn().Close(context.Background())
		}
	}()
	if _, err = conn.Exec(ctx, "CREATE TABLE IF NOT EXISTS schema_migrations (version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())"); err != nil {
		return err
	}
	var hasHistory, hasBaseline bool
	if err = conn.QueryRow(ctx, "SELECT EXISTS(SELECT FROM schema_migrations), EXISTS(SELECT FROM schema_migrations WHERE version=$1)", initialVersion).Scan(&hasHistory, &hasBaseline); err != nil {
		return err
	}
	if hasHistory && !hasBaseline {
		// Both pre-v1 distributions at 057 have the baseline schema. Their
		// ledgers differ by the name of the distribution-specific 043 migration.
		var ledger string
		if err = conn.QueryRow(ctx, `SELECT encode(sha256(convert_to(string_agg(version, E'\n' ORDER BY version COLLATE "C"), 'UTF8')), 'hex') FROM schema_migrations`).Scan(&ledger); err != nil {
			return err
		}
		if ledger != "cef2bb2d387735dffa10e17339ce5512292b3d40aace5014522fd446bb035f62" && ledger != "6009ab7f8fac721c4a74e79515dd42543eab24b2604e57d893014ecbaf32e855" {
			if upgradeLegacy == nil {
				return fmt.Errorf("upgrade the pre-v1 database through 057 before starting this version")
			}
			if err = upgradeLegacy(ctx, conn, adminCredentials...); err != nil {
				return err
			}
		}
		if err = adoptLegacy(ctx, conn, adminCredentials); err != nil {
			return err
		}
	}
	entries, err := schema.ReadDir("schema")
	if err != nil {
		return err
	}
	for _, entry := range entries {
		version := "v1/" + entry.Name()
		var applied bool
		if err = conn.QueryRow(ctx, "SELECT EXISTS(SELECT FROM schema_migrations WHERE version=$1)", version).Scan(&applied); err != nil {
			return err
		}
		if applied {
			continue
		}
		sql, err := schema.ReadFile("schema/" + entry.Name())
		if err != nil {
			return err
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "SELECT set_config('nodedeck.system','true',true),set_config('noderivo.system','true',true)"); err == nil {
			_, err = tx.Exec(ctx, string(sql))
		}
		if err == nil {
			_, err = tx.Exec(ctx, "INSERT INTO schema_migrations(version) VALUES($1)", version)
		}
		if err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("apply migration %s: %w", version, err)
		}
		if err = tx.Commit(ctx); err != nil {
			return err
		}
	}
	if len(adminCredentials) == 2 {
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if err = bootstrapAdmin(ctx, tx, adminCredentials[0], adminCredentials[1]); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	return nil
}

// A pre-release database initialized without an administrator could reach 057
// with nullable credential owners. Complete that handover before recording v1.
func adoptLegacy(ctx context.Context, conn *pgxpool.Conn, credentials []string) error {
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		var nullable bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (
            SELECT FROM pg_attribute WHERE attrelid IN ('cli_tokens'::regclass, 'admin_sessions'::regclass)
            AND attname='user_id' AND NOT attnotnull)`).Scan(&nullable); err != nil {
			return err
		}
		if nullable {
			if len(credentials) != 2 {
				return fmt.Errorf("administrator credentials required to finish legacy ownership migration")
			}
			if err := bootstrapAdmin(ctx, tx, credentials[0], credentials[1]); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE admin_sessions SET user_id=(SELECT id FROM users WHERE role='admin') WHERE user_id IS NULL;
                UPDATE cli_tokens SET user_id=(SELECT id FROM users WHERE role='admin') WHERE user_id IS NULL;
                ALTER TABLE admin_sessions ALTER COLUMN user_id SET NOT NULL;
                ALTER TABLE cli_tokens ALTER COLUMN user_id SET NOT NULL;`); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, "INSERT INTO schema_migrations(version) VALUES($1)", initialVersion)
		return err
	})
}
