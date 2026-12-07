package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/miaonex/noderivo/server/internal/database"
	"github.com/miaonex/noderivo/server/internal/domain"
)

func TestDeleteNodeRetiresPlacementAndPreservesAuditPostgres17(t *testing.T) {
	pool := newIntegrationDatabase(t)
	ctx := context.Background()
	if err := database.Migrate(ctx, pool, "admin", "test-hash"); err != nil {
		t.Fatal(err)
	}
	var userID, workspaceID string
	if err := pool.QueryRow(ctx, `SELECT u.id::text,w.id::text FROM users u JOIN workspaces w ON w.owner_user_id=u.id WHERE u.role='admin'`).Scan(&userID, &workspaceID); err != nil {
		t.Fatal(err)
	}
	scope := WithWorkspace(ctx, workspaceID)
	st := NewPostgres(pool)
	node, err := st.CreateNode(scope, domain.NodeInput{Name: "retired-node", Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	var resourceID, targetID string
	if err := pool.QueryRow(ctx, `INSERT INTO components(id,slug,name,kind,status,source,legacy_service_id,workspace_id,managed_at)
		VALUES(gen_random_uuid(),'retired-db','Retired DB','postgres','RUNNING','manual',gen_random_uuid(),$1,now()) RETURNING id::text`, workspaceID).Scan(&resourceID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO component_placements
		(component_id,node_id,runtime_type,endpoint_type,endpoint_host,endpoint_port,status,source,legacy_service_id,target_type)
		VALUES($1,$2,'systemd','host','127.0.0.1',5432,'RUNNING','manual',gen_random_uuid(),'postgres') RETURNING legacy_service_id::text`, resourceID, node.ID).Scan(&targetID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO component_capabilities(component_id,type,status,legacy_service_id) VALUES($1,'postgres','AVAILABLE',$2)`, resourceID, targetID); err != nil {
		t.Fatal(err)
	}
	tokenID, err := st.CreateCLIToken(scope, "retired-cli", "retired-token-hash", userID, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	auditID, err := st.CreateTunnelAudit(scope, tokenID, "retired-cli", domain.TunnelAuditInput{
		ServiceID: targetID, Transport: "relay", LocalHost: "127.0.0.1", LocalPort: 31314,
		TargetHost: "127.0.0.1", TargetPort: 5432,
	})
	if err != nil {
		t.Fatal(err)
	}
	var upgradeAuditID string
	if err := st.pool.QueryRow(scope, `INSERT INTO agent_upgrade_audits(node_id,target_version,status)
		VALUES($1,'test','REQUESTED') RETURNING id::text`, node.ID).Scan(&upgradeAuditID); err != nil {
		t.Fatal(err)
	}
	var otherWorkspace string
	if err := pool.QueryRow(ctx, `WITH u AS (INSERT INTO users(username,password_hash,role) VALUES('other-delete-node','test-hash','user') RETURNING id)
		INSERT INTO workspaces(owner_user_id,name) SELECT id,'Other Node Workspace' FROM u RETURNING id::text`).Scan(&otherWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteNode(WithWorkspace(ctx, otherWorkspace), node.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace delete = %v", err)
	}
	if err := st.DeleteNode(scope, node.ID); err != nil {
		t.Fatalf("delete Node with Placement and Audit: %v", err)
	}
	if _, err := st.GetNode(scope, node.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted Node still visible: %v", err)
	}
	var placements, managed, tunnelAudits, upgradeAudits int
	if err := pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM component_placements WHERE node_id=$1),
		(SELECT count(*) FROM components WHERE id=$2 AND managed_at IS NOT NULL AND archived_at IS NULL),
		(SELECT count(*) FROM tunnel_audits WHERE id=$3 AND node_id=$1 AND workspace_id=$5),
		(SELECT count(*) FROM agent_upgrade_audits WHERE id=$4 AND node_id=$1 AND workspace_id=$5)`, node.ID, resourceID, auditID, upgradeAuditID, workspaceID).Scan(&placements, &managed, &tunnelAudits, &upgradeAudits); err != nil {
		t.Fatal(err)
	}
	if placements != 0 || managed != 0 || tunnelAudits != 1 || upgradeAudits != 1 {
		t.Fatalf("after delete: Placements=%d managed=%d Tunnel Audits=%d Upgrade Audits=%d", placements, managed, tunnelAudits, upgradeAudits)
	}
	for _, table := range []string{"tunnel_audits", "agent_upgrade_audits"} {
		var count int
		if err := st.pool.QueryRow(WithWorkspace(ctx, otherWorkspace), `SELECT count(*) FROM `+table+` WHERE node_id=$1`, node.ID).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s crossed Workspace after Node delete: %d %v", table, count, err)
		}
	}
}

func TestDeleteNodeKeepsResourceWithAnotherPlacementPostgres17(t *testing.T) {
	pool := newIntegrationDatabase(t)
	ctx := context.Background()
	if err := database.Migrate(ctx, pool, "admin", "test-hash"); err != nil {
		t.Fatal(err)
	}
	var workspaceID string
	if err := pool.QueryRow(ctx, `SELECT w.id::text FROM workspaces w JOIN users u ON u.id=w.owner_user_id WHERE u.role='admin'`).Scan(&workspaceID); err != nil {
		t.Fatal(err)
	}
	scope := WithWorkspace(ctx, workspaceID)
	st := NewPostgres(pool)
	first, err := st.CreateNode(scope, domain.NodeInput{Name: "removed-placement-node", Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	second, err := st.CreateNode(scope, domain.NodeInput{Name: "remaining-placement-node", Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	var resourceID string
	if err := pool.QueryRow(ctx, `INSERT INTO components(id,slug,name,kind,status,source,legacy_service_id,workspace_id,managed_at)
		VALUES(gen_random_uuid(),'shared-placement-db','Shared DB','postgres','RUNNING','manual',gen_random_uuid(),$1,now()) RETURNING id::text`, workspaceID).Scan(&resourceID); err != nil {
		t.Fatal(err)
	}
	for _, nodeID := range []string{first.ID, second.ID} {
		if _, err := pool.Exec(ctx, `INSERT INTO component_placements
			(component_id,node_id,runtime_type,endpoint_type,endpoint_host,endpoint_port,status,source,legacy_service_id,target_type)
			VALUES($1,$2,'systemd','host','127.0.0.1',5432,'RUNNING','manual',gen_random_uuid(),'postgres')`, resourceID, nodeID); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.DeleteNode(scope, first.ID); err != nil {
		t.Fatal(err)
	}
	var managed, remaining int
	if err := pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM components WHERE id=$1 AND managed_at IS NOT NULL AND archived_at IS NULL),
		(SELECT count(*) FROM component_placements WHERE component_id=$1 AND node_id=$2)`, resourceID, second.ID).Scan(&managed, &remaining); err != nil {
		t.Fatal(err)
	}
	if managed != 1 || remaining != 1 {
		t.Fatalf("shared Resource after Node removal: managed=%d remaining Placements=%d", managed, remaining)
	}
}
