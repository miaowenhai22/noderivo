package store

import (
	"context"
	"testing"
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
	"github.com/miaonex/noderivo/server/internal/database"
)

func TestTLSProblemLifecycleIntegration(t *testing.T) {
	pool := newIntegrationDatabase(t)
	ctx := context.Background()
	if err := database.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := BootstrapAdmin(ctx, pool, "admin", "integration-bcrypt-placeholder"); err != nil {
		t.Fatal(err)
	}
	var workspace, node string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM workspaces LIMIT 1`).Scan(&workspace); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO nodes(name,workspace_id,last_seen_at) VALUES('tls-test',$1,now()) RETURNING id::text`, workspace).Scan(&node); err != nil {
		t.Fatal(err)
	}
	route := protocol.IngressRoute{Key: "stable-endpoint", Source: "nginx", Instance: "host", Hostname: "api.example.com", EntryPoint: "443", TLSEnabled: true, Domains: []string{"api.example.com"}, Listeners: []string{":443"}}
	apply := func(status string) {
		t.Helper()
		route.TLS = &protocol.TLSProbeResult{Status: status, CheckedAt: time.Now().UTC(), ErrorCode: "CERTIFICATE_EXPIRING"}
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := applyIngressRoutes(ctx, tx, node, protocol.IngressModule{Sources: []protocol.IngressSource{{Source: "nginx", Instance: "host", Status: "complete", Routes: []protocol.IngressRoute{route}}}}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	store := NewPostgres(pool)
	reconcile := func() {
		t.Helper()
		if err := store.ReconcileProblems(ctx, 90*time.Second, 90*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	list := func() int {
		t.Helper()
		items, err := store.ListProblems(ctx, 50, 0, 90*time.Second, 90*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, p := range items {
			if p.Type == "TLS_CERTIFICATE" {
				n++
			}
		}
		return n
	}
	apply("warning")
	reconcile()
	if list() != 1 {
		t.Fatal("warning absent")
	}
	if _, err := pool.Exec(ctx, `UPDATE problems SET acknowledged_at=now() WHERE type='TLS_CERTIFICATE'`); err != nil {
		t.Fatal(err)
	}
	apply("critical")
	reconcile()
	if list() != 1 {
		t.Fatal("critical duplicated or hidden by acknowledgement")
	}
	var severity string
	if err := pool.QueryRow(ctx, `SELECT severity FROM problems WHERE type='TLS_CERTIFICATE' AND resolved_at IS NULL`).Scan(&severity); err != nil {
		t.Fatal(err)
	}
	if severity != "CRITICAL" {
		t.Fatalf("severity=%s", severity)
	}
	if _, err := pool.Exec(ctx, `UPDATE nodes SET last_seen_at=now()-interval '5 minutes' WHERE id=$1`, node); err != nil {
		t.Fatal(err)
	}
	reconcile()
	var unresolved int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM problems WHERE type='TLS_CERTIFICATE' AND resolved_at IS NULL`).Scan(&unresolved); err != nil {
		t.Fatal(err)
	}
	if unresolved != 1 {
		t.Fatal("offline resolved persistent fault")
	}
	if _, err := pool.Exec(ctx, `UPDATE nodes SET last_seen_at=now() WHERE id=$1`, node); err != nil {
		t.Fatal(err)
	}
	apply("healthy")
	reconcile()
	if list() != 0 {
		t.Fatal("healthy certificate still current")
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM problems WHERE type='TLS_CERTIFICATE' AND resolved_at IS NULL`).Scan(&unresolved); err != nil {
		t.Fatal(err)
	}
	if unresolved != 0 {
		t.Fatal("healthy certificate not resolved")
	}
}
