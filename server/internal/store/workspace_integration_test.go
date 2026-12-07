package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/miaonex/noderivo/server/internal/database"
	"github.com/miaonex/noderivo/server/internal/domain"
)

func TestPersonalWorkspaceIsolation(t *testing.T) {
	pool := newIntegrationDatabase(t)
	ctx := context.Background()
	if err := database.Migrate(ctx, pool, "admin", "test-hash"); err != nil {
		t.Fatal(err)
	}
	var adminWorkspace, userWorkspace string
	if err := pool.QueryRow(ctx, `SELECT w.id::text FROM workspaces w JOIN users u ON u.id=w.owner_user_id WHERE u.role='admin'`).Scan(&adminWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `WITH u AS (INSERT INTO users(username,password_hash,role) VALUES('yajuan','test-hash','user') RETURNING id)
		INSERT INTO workspaces(owner_user_id,name) SELECT id,'Personal' FROM u RETURNING id::text`).Scan(&userWorkspace); err != nil {
		t.Fatal(err)
	}
	adminCtx, userCtx := WithWorkspace(ctx, adminWorkspace), WithWorkspace(ctx, userWorkspace)
	st := NewPostgres(pool)
	createNode := func(scope context.Context, name string) domain.Node {
		node, err := st.CreateNode(scope, domain.NodeInput{Name: name, Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}})
		if err != nil {
			t.Fatal(err)
		}
		return node
	}
	adminNode, userNode := createNode(adminCtx, "admin-node"), createNode(userCtx, "yajuan-node")
	if err := st.TouchNode(adminCtx, adminNode.ID, "test"); err != nil {
		t.Fatal(err)
	}
	if err := st.TouchNode(userCtx, userNode.ID, "test"); err != nil {
		t.Fatal(err)
	}
	sshFor := func(scope context.Context, nodeID string) domain.Service {
		items, err := st.ListServices(scope, nodeID)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item.Type == "ssh" {
				return item
			}
		}
		t.Fatalf("SSH Service missing for Node %s", nodeID)
		return domain.Service{}
	}
	adminSSH, userSSH := sshFor(adminCtx, adminNode.ID), sshFor(userCtx, userNode.ID)
	if _, err := st.GetNode(userCtx, adminNode.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace Node read: %v", err)
	}
	if _, err := st.UpdateNode(userCtx, adminNode.ID, domain.NodeInput{Name: "stolen", Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace Node update: %v", err)
	}
	if err := st.DeleteNode(userCtx, adminNode.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace Node delete: %v", err)
	}
	if nodes, err := st.ListNodes(userCtx, 100, 0); err != nil || len(nodes) != 1 || nodes[0].ID != userNode.ID {
		t.Fatalf("Node list leaked: %+v %v", nodes, err)
	}
	adminBusiness, err := st.CreateBusiness(adminCtx, domain.BusinessInput{Slug: "admin-business", Name: "Admin Business"})
	if err != nil {
		t.Fatal(err)
	}
	userBusiness, err := st.CreateBusiness(userCtx, domain.BusinessInput{Slug: "yajuan-business", Name: "Yajuan Business"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateBusiness(userCtx, adminBusiness.Slug, domain.BusinessInput{Slug: "stolen-business", Name: "Stolen"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace Business update: %v", err)
	}
	if err := st.DeleteBusiness(userCtx, adminBusiness.Slug); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace Business delete: %v", err)
	}
	if _, err := st.CreateBusiness(userCtx, domain.BusinessInput{Slug: adminBusiness.Slug, Name: "Same Slug In Personal Workspace"}); err != nil {
		t.Fatalf("Business slug should be scoped to Workspace: %v", err)
	}
	if items, err := st.ListBusinesses(userCtx); err != nil || len(items) != 2 {
		t.Fatalf("Business list leaked: %+v %v", items, err)
	}
	if visible, err := st.GetBusinessBySlug(userCtx, adminBusiness.Slug); err != nil || visible.ID == adminBusiness.ID {
		t.Fatalf("cross-Workspace Business read: %+v %v", visible, err)
	}
	serviceInput := func(nodeID, name string, businessID *string) domain.ServiceInput {
		return domain.ServiceInput{NodeID: nodeID, Name: name, Slug: name, Type: "postgres", Status: "RUNNING", RuntimeType: "systemd", EndpointType: "host", EndpointHost: "127.0.0.1", EndpointPort: 5432, BusinessID: businessID}
	}
	adminService, err := st.CreateService(adminCtx, serviceInput(adminNode.ID, "admin-db", &adminBusiness.ID))
	if err != nil {
		t.Fatal(err)
	}
	userService, err := st.CreateService(userCtx, serviceInput(userNode.ID, "yajuan-db", &userBusiness.ID))
	if err != nil {
		t.Fatal(err)
	}
	if own, err := st.GetService(userCtx, userService.ID); err != nil || own.ID != userService.ID {
		t.Fatalf("own Service missing: %+v %v", own, err)
	}
	if _, err := st.GetService(userCtx, adminService.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace Service read: %v", err)
	}
	if _, err := st.UpdateService(userCtx, adminService.ID, serviceInput(userNode.ID, "stolen-db", nil)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace Service update: %v", err)
	}
	if err := st.DeleteService(userCtx, adminService.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace Service delete: %v", err)
	}
	if services, err := st.ListServices(userCtx, ""); err != nil || len(services) != 2 {
		t.Fatalf("Service list leaked: %+v %v", services, err)
	}
	if _, err := st.GetResource(userCtx, adminSSH.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace Resource read: %v", err)
	}
	if _, err := st.UpdateResource(userCtx, adminSSH.ID, domain.ResourceInput{Name: "Stolen", Slug: "stolen-ssh"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace Resource update: %v", err)
	}
	if err := st.ArchiveResource(userCtx, adminSSH.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace Resource archive: %v", err)
	}
	if _, err := st.ResolveResourceCapability(userCtx, "", adminSSH.ID, "ssh"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace resolution: %v", err)
	}
	if _, err := st.CreateService(userCtx, serviceInput(adminNode.ID, "cross-node", nil)); err == nil {
		t.Fatal("cross-Workspace Service to Node accepted")
	}
	if _, err := st.CreateService(userCtx, serviceInput(userNode.ID, "cross-business", &adminBusiness.ID)); err == nil {
		t.Fatal("cross-Workspace Service to Business accepted")
	}
	for _, linked := range []bool{true, false} {
		if _, err := st.SetResourceBusiness(userCtx, userSSH.ID, adminBusiness.ID, linked); !errors.Is(err, ErrNotFound) {
			t.Fatalf("cross-workspace incremental business link: %v", err)
		}
	}
	if _, err := st.ReplaceResourceBusinesses(userCtx, userSSH.ID, []string{adminBusiness.ID}); err == nil {
		t.Fatal("cross-Workspace Resource to Business link accepted")
	}
	if resources, err := st.ListResources(userCtx, "", "", "", false); err != nil || len(resources) != 1 || resources[0].ID != userSSH.ID {
		t.Fatalf("Resource list leaked: %+v %v", resources, err)
	}
	if _, err := st.ResolveResourceCapability(userCtx, "", userSSH.ID, "ssh"); err != nil {
		t.Fatalf("own Resource resolution failed: %v", err)
	}
	if err := st.ReplaceNodeToken(userCtx, adminNode.ID, "unauthorized-token-hash"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace Agent Token rotation: %v", err)
	}
	if err := st.ReplaceNodeToken(userCtx, userNode.ID, "user-agent-token-hash"); err != nil {
		t.Fatalf("own Agent Token rotation: %v", err)
	}
	if nodeID, err := st.AuthenticateNodeToken(ctx, "user-agent-token-hash"); err != nil || nodeID != userNode.ID {
		t.Fatalf("Agent Token lost Node binding: %s %v", nodeID, err)
	}
	var userID string
	if err := pool.QueryRow(ctx, `SELECT owner_user_id::text FROM workspaces WHERE id=$1`, userWorkspace).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	cliTokenID, err := st.CreateCLIToken(userCtx, "user-cli", "user-cli-token-hash", userID, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE components SET managed_at=now() WHERE id IN ($1,$2)`, userService.ID, adminService.ID); err != nil {
		t.Fatal(err)
	}
	auditInput := domain.TunnelAuditInput{ServiceID: adminService.ID, Transport: "relay", LocalHost: "127.0.0.1", LocalPort: 31001, TargetHost: "127.0.0.1", TargetPort: 5432, ClientVersion: "test"}
	if _, err := st.CreateTunnelAudit(userCtx, cliTokenID, "spoofed", auditInput); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace service_id Audit: %v", err)
	}
	auditInput.ServiceID = userService.ID
	auditID, err := st.CreateTunnelAudit(userCtx, cliTokenID, "spoofed", auditInput)
	if err != nil {
		t.Fatal(err)
	}
	var auditUserID, auditWorkspaceID, auditUserName string
	if err := pool.QueryRow(ctx, `SELECT user_id::text,workspace_id::text,user_name FROM tunnel_audits WHERE id=$1`, auditID).Scan(&auditUserID, &auditWorkspaceID, &auditUserName); err != nil {
		t.Fatal(err)
	}
	if auditUserID != userID || auditWorkspaceID != userWorkspace || auditUserName != "yajuan" {
		t.Fatalf("Audit principal mismatch: user=%s workspace=%s name=%s", auditUserID, auditWorkspaceID, auditUserName)
	}
	var adminID string
	if err := pool.QueryRow(ctx, `SELECT owner_user_id::text FROM workspaces WHERE id=$1`, adminWorkspace).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddWorkspaceMember(ctx, adminWorkspace, adminID, "yajuan"); err != nil {
		t.Fatal(err)
	}
	auditInput.ServiceID = adminService.ID
	if _, err := st.CreateTunnelAudit(userCtx, cliTokenID, "spoofed", auditInput); !errors.Is(err, ErrNotFound) {
		t.Fatalf("member CLI crossed unselected Workspace: %v", err)
	}
	sharedCtx := WithWorkspace(ctx, adminWorkspace)
	sharedAuditID, err := st.CreateTunnelAudit(sharedCtx, cliTokenID, "spoofed", auditInput)
	if err != nil {
		t.Fatalf("member CLI Audit in selected Workspace: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT user_id::text,workspace_id::text FROM tunnel_audits WHERE id=$1`, sharedAuditID).Scan(&auditUserID, &auditWorkspaceID); err != nil {
		t.Fatal(err)
	}
	if auditUserID != userID || auditWorkspaceID != adminWorkspace {
		t.Fatalf("member CLI Audit principal mismatch: %s %s", auditUserID, auditWorkspaceID)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO service_candidates(node_id,discovery_key,suggested_name,type,runtime_type,endpoint_type,endpoint_host,endpoint_port)
		VALUES($1,'candidate-admin','Admin Candidate','postgres','systemd','host','127.0.0.1',5432),
		($2,'candidate-user','Yajuan Candidate','postgres','systemd','host','127.0.0.1',5432)`, adminNode.ID, userNode.ID); err != nil {
		t.Fatal(err)
	}
	candidates, err := st.ListServiceCandidates(userCtx, "PENDING")
	if err != nil || len(candidates) != 1 || candidates[0].NodeID != userNode.ID {
		t.Fatalf("Discovery leaked: %+v %v", candidates, err)
	}
	if _, err := st.GetServiceCandidate(userCtx, candidates[0].ID); err != nil {
		t.Fatalf("own Candidate missing: %v", err)
	}
	var adminCandidateID string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM service_candidates WHERE node_id=$1`, adminNode.ID).Scan(&adminCandidateID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetServiceCandidate(userCtx, adminCandidateID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace Candidate read: %v", err)
	}
	if _, err := st.ClassifyServiceCandidate(userCtx, adminCandidateID, domain.CandidateClassificationInput{Mode: "existing", ComponentID: userSSH.ID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace Candidate classification: %v", err)
	}
}
