package store

import (
	"context"
	"testing"

	"github.com/miaonex/noderivo/internal/protocol"
	"github.com/miaonex/noderivo/server/internal/database"
	"github.com/miaonex/noderivo/server/internal/domain"
)

func TestHostSocketResourceAndProfileDoNotTransferToReplacement(t *testing.T) {
	pool := newIntegrationDatabase(t)
	ctx := context.Background()
	if err := database.Migrate(ctx, pool, "admin", "test-hash"); err != nil {
		t.Fatal(err)
	}
	var workspaceID, adminID string
	if err := pool.QueryRow(ctx, `SELECT w.id::text,u.id::text FROM workspaces w JOIN users u ON u.id=w.owner_user_id WHERE u.role='admin'`).Scan(&workspaceID, &adminID); err != nil {
		t.Fatal(err)
	}
	ctx = WithWorkspace(ctx, workspaceID)
	st := NewPostgres(pool)
	node, err := st.CreateNode(ctx, domain.NodeInput{Name: "host-node", Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE nodes SET agent_version='0.2.31' WHERE id=$1`, node.ID); err != nil {
		t.Fatal(err)
	}
	reconcile := func(inode string) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		snapshot := &protocol.ServicesSnapshot{HostTCPComplete: true, HostTCP: []protocol.HostTCPEndpoint{{Address: "::", Port: 8081, Inode: inode}}}
		if err := reconcileHostEndpoints(ctx, tx, node.ID, snapshot); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	reconcile("101")
	{
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := reconcileHostEndpoints(ctx, tx, node.ID, &protocol.ServicesSnapshot{}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var oldID string
	if err := pool.QueryRow(ctx, `SELECT c.id::text FROM components c JOIN component_placements p ON p.component_id=c.id WHERE p.node_id=$1 AND p.runtime_ref='socket:101'`, node.ID).Scan(&oldID); err != nil {
		t.Fatal(err)
	}
	raw, err := st.GetResource(ctx, oldID)
	if err != nil || !raw.NeedsReview {
		t.Fatalf("raw listener review: %v", err)
	}
	named, err := st.SetResourceLabel(ctx, oldID, "验收服务")
	if err != nil || named.NeedsReview || named.Slug != raw.Slug || named.Name != raw.Name || named.DisplayLabel != "验收服务" {
		t.Fatalf("rename changed identity or review status: %v", err)
	}
	service, err := st.GetService(ctx, oldID)
	if err != nil || service.Source != "host" || service.EndpointHost != "::1" {
		t.Fatalf("host target: %+v %v", service, err)
	}
	if err := st.ValidateDockerTunnelTarget(ctx, service); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ConfirmHTTPProfile(ctx, oldID, oldID, adminID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.GetApprovedHTTPProfile(ctx, oldID); err != nil {
		t.Fatal(err)
	}
	checkTarget := func(origin string) {
		t.Helper()
		target, err := st.GetWebAccessTarget(ctx, oldID)
		if err != nil || target.Service.RuntimeRef == nil || *target.Service.RuntimeRef != "socket:101" || target.Service.ID != service.ID || target.Policy.WorkspaceID != workspaceID || target.GatewayOrigin != origin {
			t.Fatalf("unexpected socket or gateway selection: %v", err)
		}
	}
	checkTarget("")
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET gateway_origin='https://workspace.test' WHERE id=$1`, workspaceID); err != nil {
		t.Fatal(err)
	}
	checkTarget("https://workspace.test")
	if _, err := pool.Exec(ctx, `UPDATE nodes SET gateway_origin='https://node.test' WHERE id=$1`, node.ID); err != nil {
		t.Fatal(err)
	}
	checkTarget("https://node.test")
	if _, err := pool.Exec(ctx, `UPDATE components SET last_discovered_at=now()-interval '16 minutes' WHERE id=$1`, oldID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetWebAccessTarget(ctx, oldID); err == nil {
		t.Fatal("stale socket accepted")
	}
	reconcile("101")
	checkTarget("https://node.test")
	reconcile("102")
	if _, err := st.GetWebAccessTarget(ctx, oldID); err == nil {
		t.Fatal("replacement inherited web access")
	}
	if _, _, err := st.GetApprovedHTTPProfile(ctx, oldID); err == nil {
		t.Fatal("old HTTP Profile survived socket replacement")
	}
	var newID string
	if err := pool.QueryRow(ctx, `SELECT c.id::text FROM components c JOIN component_placements p ON p.component_id=c.id WHERE p.node_id=$1 AND p.runtime_ref='socket:102'`, node.ID).Scan(&newID); err != nil {
		t.Fatal(err)
	}
	fresh, err := st.GetResource(ctx, newID)
	if err != nil || fresh.DisplayLabel != "" || !fresh.NeedsReview {
		t.Fatalf("replacement inherited presentation: %v", err)
	}
	if newID == oldID {
		t.Fatal("replacement socket reused Resource identity")
	}
	if _, _, err := st.GetApprovedHTTPProfile(ctx, newID); err == nil {
		t.Fatal("new Resource inherited HTTP Profile")
	}
	if _, err := pool.Exec(ctx, `UPDATE nodes SET agent_version='0.2.28' WHERE id=$1`, node.ID); err != nil {
		t.Fatal(err)
	}
	newService, err := st.GetService(ctx, newID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ValidateDockerTunnelTarget(ctx, newService); err == nil {
		t.Fatal("old Agent accepted host socket target")
	}
}
