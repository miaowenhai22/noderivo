package store

import (
	"context"
	"testing"

	"github.com/miaonex/noderivo/internal/protocol"
	"github.com/miaonex/noderivo/server/internal/database"
)

func TestIngressIndependentSourceLifecycleIntegration(t *testing.T) {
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
	if err := pool.QueryRow(ctx, `INSERT INTO nodes(name,workspace_id) VALUES('ingress-test',$1) RETURNING id::text`, workspace).Scan(&node); err != nil {
		t.Fatal(err)
	}
	caddy := protocol.IngressRoute{Key: "caddy-route", Source: "caddy", Domains: []string{"caddy.example.com"}, Hostname: "caddy.example.com"}
	haproxy := protocol.IngressRoute{Key: "haproxy-route", Source: "haproxy", Domains: []string{"ha.example.com"}, Hostname: "ha.example.com"}
	apply := func(sources ...protocol.IngressSource) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := applyIngressRoutes(ctx, tx, node, protocol.IngressModule{Sources: sources}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	count := func(source string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM node_ingress_routes WHERE node_id=$1 AND source=$2 AND removed_at IS NULL`, node, source).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	apply(protocol.IngressSource{Source: "caddy", Instance: "host", Status: "complete", Routes: []protocol.IngressRoute{caddy}}, protocol.IngressSource{Source: "haproxy", Instance: "host", Status: "complete", Routes: []protocol.IngressRoute{haproxy}})
	if count("caddy") != 1 || count("haproxy") != 1 {
		t.Fatal("initial routes missing")
	}
	apply(protocol.IngressSource{Source: "caddy", Instance: "host", Status: "failed", ErrorCode: "COLLECTION_FAILED"}, protocol.IngressSource{Source: "haproxy", Instance: "host", Status: "complete", Routes: []protocol.IngressRoute{haproxy}})
	if count("caddy") != 1 || count("haproxy") != 1 {
		t.Fatal("failed source removed independent routes")
	}
	routes, err := NewPostgres(pool).ListNodeIngressRoutes(ctx, node)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range routes {
		if r.Source == "caddy" && r.DiscoveryStatus != "stale" {
			t.Fatalf("failed caddy freshness=%s", r.DiscoveryStatus)
		}
	}
	apply(protocol.IngressSource{Source: "caddy", Instance: "host", Status: "partial"})
	if count("caddy") != 1 {
		t.Fatal("partial source removed route")
	}
	apply(protocol.IngressSource{Source: "caddy", Instance: "host", Status: "complete"})
	if count("caddy") != 0 || count("haproxy") != 1 {
		t.Fatal("complete source did not retire only missing route")
	}
}
