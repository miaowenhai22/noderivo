package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestReadOneScopeDoesNotSurviveConnectionReuse(t *testing.T) {
	ctx := context.Background()
	cfg := newIntegrationDatabase(t).Config()
	cfg.MaxConns = 1
	raw, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	pool := scopedPool{raw: raw}
	const settings = `SELECT current_setting('noderivo.system'),coalesce(current_setting('noderivo.workspace_id',true),''),current_setting('plan_cache_mode')`
	var originalSystem, originalWorkspace, originalPlan string
	if err := raw.QueryRow(ctx, settings).Scan(&originalSystem, &originalWorkspace, &originalPlan); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ id, system string }{{"first", "false"}, {"", "true"}, {"second", "false"}} {
		id := tc.id
		scoped := WithWorkspace(ctx, id)
		var system, workspace, plan string
		if err := pool.readOne(scoped, settings).Scan(&system, &workspace, &plan); err != nil {
			t.Fatal(err)
		}
		if workspace != id || system != tc.system || plan != "force_generic_plan" {
			t.Fatal("unexpected transaction scope")
		}
		if err := pool.readOne(scoped, `SELECT 1/0`).Scan(new(int)); err == nil {
			t.Fatal("missing query error")
		}
		if err := raw.QueryRow(ctx, settings).Scan(&system, &workspace, &plan); err != nil {
			t.Fatal(err)
		}
		if workspace != originalWorkspace || system != originalSystem || plan != originalPlan {
			t.Fatal("transaction settings leaked to next borrower")
		}
	}
}
