package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/miaonex/noderivo/server/internal/database"
	"github.com/miaonex/noderivo/server/internal/domain"
)

func TestResourceTargetWithoutServiceRowPostgres17(t *testing.T) {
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
	node, err := st.CreateNode(scope, domain.NodeInput{Name: "direct-target-node", Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	var resourceID string
	if err := pool.QueryRow(ctx, `INSERT INTO components(id,slug,name,kind,status,source,legacy_service_id,workspace_id,managed_at)
		VALUES(gen_random_uuid(),'direct-target-db','Direct target DB','postgres','RUNNING','manual',gen_random_uuid(),$1,now()) RETURNING id::text`, workspaceID).Scan(&resourceID); err != nil {
		t.Fatal(err)
	}
	var targetID string
	if err := pool.QueryRow(ctx, `INSERT INTO component_placements
		(component_id,node_id,runtime_type,endpoint_type,endpoint_host,endpoint_port,status,source,legacy_service_id,target_type)
		VALUES($1,$2,'systemd','host','127.0.0.1',5432,'RUNNING','manual',gen_random_uuid(),'postgres') RETURNING legacy_service_id::text`, resourceID, node.ID).Scan(&targetID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO component_capabilities(component_id,type,status,legacy_service_id)
		VALUES($1,'postgres','AVAILABLE',$2)`, resourceID, targetID); err != nil {
		t.Fatal(err)
	}
	var oldTable *string
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.services')::text`).Scan(&oldTable); err != nil || oldTable != nil {
		t.Fatalf("obsolete Service table is still present: %v %v", oldTable, err)
	}
	target, err := st.GetService(scope, targetID)
	if err != nil || target.NodeID != node.ID || target.EndpointPort != 5432 || target.Type != "postgres" {
		t.Fatalf("direct Placement target: %+v %v", target, err)
	}
	if level, err := st.GetServiceAccessPolicy(scope, targetID); err != nil || level != "standard" {
		t.Fatalf("direct Placement access policy: %q %v", level, err)
	}
	var otherWorkspace string
	if err := pool.QueryRow(ctx, `WITH u AS (INSERT INTO users(username,password_hash,role) VALUES('other-direct-target','test-hash','user') RETURNING id)
		INSERT INTO workspaces(owner_user_id,name) SELECT id,'Other target Workspace' FROM u RETURNING id::text`).Scan(&otherWorkspace); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetService(WithWorkspace(ctx, otherWorkspace), targetID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("direct Placement crossed Workspace: %v", err)
	}
	tokenID, err := st.CreateCLIToken(scope, "direct-target-cli", "direct-target-token-hash", userID, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	auditID, err := st.CreateTunnelAudit(scope, tokenID, "ignored", domain.TunnelAuditInput{
		ServiceID: targetID, Transport: "relay", LocalHost: "127.0.0.1", LocalPort: 31313,
		TargetHost: "127.0.0.1", TargetPort: 5432,
	})
	if err != nil {
		t.Fatalf("direct Placement Tunnel Audit: %v", err)
	}
	var auditResourceID string
	if err := st.pool.QueryRow(scope, `SELECT resource_id::text FROM tunnel_audits WHERE id=$1`, auditID).Scan(&auditResourceID); err != nil || auditResourceID != resourceID {
		t.Fatalf("direct Placement Audit ownership: %q %v", auditResourceID, err)
	}
	var foreignAuditCount int
	if err := st.pool.QueryRow(WithWorkspace(ctx, otherWorkspace), `SELECT count(*) FROM tunnel_audits WHERE id=$1`, auditID).Scan(&foreignAuditCount); err != nil || foreignAuditCount != 0 {
		t.Fatalf("historical Tunnel Audit crossed Workspace: %d %v", foreignAuditCount, err)
	}
}
