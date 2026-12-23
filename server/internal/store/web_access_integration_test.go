package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/miaonex/noderivo/internal/protocol"
	"github.com/miaonex/noderivo/server/internal/database"
	"github.com/miaonex/noderivo/server/internal/domain"
)

func TestHTTPProfileOwnershipAndWebAuditPostgres17(t *testing.T) {
	pool := newIntegrationDatabase(t)
	ctx := context.Background()
	if err := database.Migrate(ctx, pool, "admin", "test-hash"); err != nil {
		t.Fatal(err)
	}
	var adminID, adminWorkspace, otherID, otherWorkspace string
	if err := pool.QueryRow(ctx, `SELECT u.id::text,w.id::text FROM users u JOIN workspaces w ON w.owner_user_id=u.id WHERE u.role='admin'`).Scan(&adminID, &adminWorkspace); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `WITH u AS (INSERT INTO users(username,password_hash,role) VALUES('other-web-user','test-hash','user') RETURNING id)
		INSERT INTO workspaces(owner_user_id,name) SELECT id,'Other' FROM u RETURNING owner_user_id::text,id::text`).Scan(&otherID, &otherWorkspace); err != nil {
		t.Fatal(err)
	}
	adminCtx, otherCtx := WithWorkspace(ctx, adminWorkspace), WithWorkspace(ctx, otherWorkspace)
	st := NewPostgres(pool)
	makeTCPResources := func(scope context.Context, name, containerID string, ports ...int) []domain.Component {
		t.Helper()
		node, err := st.CreateNode(scope, domain.NodeInput{Name: name, Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}})
		if err != nil {
			t.Fatal(err)
		}
		endpoints := make([]protocol.TCPEndpoint, 0, len(ports))
		for _, port := range ports {
			endpoints = append(endpoints, protocol.TCPEndpoint{Port: port, Source: "listening", Address: "0.0.0.0"})
		}
		_, err = st.ApplyReport(ctx, node.ID, protocol.Report{ProtocolVersion: protocol.Version, ReportID: name + "-report", AgentVersion: "test", SampledAt: time.Now().UTC(), Docker: protocol.DockerModule{ModuleState: protocol.ModuleState{Success: true, Complete: true}, Data: &protocol.DockerSnapshot{Containers: []protocol.Container{{ContainerID: containerID, Name: name + "-container", Image: "test-http", State: "running", TCPEndpoints: endpoints, EndpointScan: "complete"}}}}})
		if err != nil {
			t.Fatal(err)
		}
		items, err := st.ListResources(scope, "", "", "", false)
		if err != nil {
			t.Fatal(err)
		}
		var tcp []domain.Component
		for _, item := range items {
			if item.Kind == "tcp" {
				tcp = append(tcp, item)
			}
		}
		if len(tcp) != len(ports) {
			t.Fatalf("TCP resources: got %d, want %d: %+v", len(tcp), len(ports), items)
		}
		return tcp
	}
	owned := makeTCPResources(adminCtx, "admin-web-node", strings.Repeat("a", 64), 8080, 9090)
	foreign := makeTCPResources(otherCtx, "other-web-node", strings.Repeat("b", 64), 8080)
	first, second := owned[0], owned[1]
	if first.TCPPort != nil && *first.TCPPort != 8080 {
		first, second = second, first
	}
	var targetType, discoveryKey string
	if err := pool.QueryRow(ctx, `SELECT target_type,discovery_key FROM component_placements WHERE legacy_service_id=$1`, first.LegacyServiceID).Scan(&targetType, &discoveryKey); err != nil || targetType != "tcp" || discoveryKey == "" {
		t.Fatalf("Placement target metadata: %q %q %v", targetType, discoveryKey, err)
	}
	initialPolicy, err := st.GetResourceAccessPolicy(adminCtx, first.ID)
	if err != nil || initialPolicy.Level != "standard" || initialPolicy.Revision != 1 {
		t.Fatalf("default Resource policy: %+v %v", initialPolicy, err)
	}
	if _, err := st.GetResourceAccessPolicy(otherCtx, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace policy read: %v", err)
	}
	if _, err := st.SetResourceAccessPolicy(adminCtx, first.ID, otherID, "sensitive"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("non-owner policy change: %v", err)
	}
	changedPolicy, err := st.SetResourceAccessPolicy(adminCtx, first.ID, adminID, "protected")
	if err != nil || changedPolicy.Revision != 2 {
		t.Fatalf("policy change: %+v %v", changedPolicy, err)
	}
	servicePolicy, err := st.GetServiceAccessPolicy(adminCtx, first.LegacyServiceID)
	if err != nil || servicePolicy != "protected" {
		t.Fatalf("CLI service policy: %q %v", servicePolicy, err)
	}
	tokenID, err := st.CreateCLIToken(ctx, "test-device", "test-cli-hash", adminID, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSession(ctx, "grant-console-session", "csrf", adminID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	grantCredential := webauthn.Credential{ID: []byte("grant-test-credential"), PublicKey: []byte("test-public-key")}
	if _, err := st.SavePasskey(ctx, adminID, "grant-console-session", "test", grantCredential); err != nil {
		t.Fatal(err)
	}
	if err := st.MarkPasskeyStepUp(ctx, "grant-console-session", adminID, grantCredential.ID); err != nil {
		t.Fatal(err)
	}
	grant, err := st.CreateCLIAccessGrant(adminCtx, tokenID, adminID, first.ID, first.LegacyServiceID, []byte(strings.Repeat("k", 32)), strings.Repeat("a", 64))
	if err != nil || grant.Approved {
		t.Fatalf("pending CLI Grant: %+v %v", grant, err)
	}
	if _, err := st.GetCLIAccessGrantForCLI(otherCtx, grant.ID, tokenID, adminID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace Grant escaped RLS: %v", err)
	}
	if _, err := st.GetCLIAccessGrantForBrowser(otherCtx, grant.ID, otherID, otherWorkspace); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-user approval read: %v", err)
	}
	approvedGrant, err := st.ApproveCLIAccessGrant(adminCtx, grant.ID, adminID, "grant-console-session")
	if err != nil || !approvedGrant.Approved {
		t.Fatalf("approve CLI Grant: %+v %v", approvedGrant, err)
	}
	if err := st.ConsumeCLIAccessGrantNonce(adminCtx, grant.ID, "test-nonce-123456789", first.LegacyServiceID); err != nil {
		t.Fatalf("consume Grant: %v", err)
	}
	if err := st.ConsumeCLIAccessGrantNonce(adminCtx, grant.ID, "test-nonce-123456789", first.LegacyServiceID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("nonce replay: %v", err)
	}
	if err := st.ValidateCLIAccessGrant(adminCtx, grant.ID); err != nil {
		t.Fatalf("valid Grant: %v", err)
	}
	staleGrant, err := st.CreateCLIAccessGrant(adminCtx, tokenID, adminID, first.ID, first.LegacyServiceID, []byte(strings.Repeat("q", 32)), strings.Repeat("c", 64))
	if err != nil {
		t.Fatalf("pending Grant before capability removal: %v", err)
	}
	var capabilityType, capabilityStatus string
	if err := pool.QueryRow(ctx, `DELETE FROM component_capabilities WHERE component_id=$1 AND legacy_service_id=$2 RETURNING type,status`, first.ID, first.LegacyServiceID).Scan(&capabilityType, &capabilityStatus); err != nil {
		t.Fatalf("remove Resource-Service association: %v", err)
	}
	if _, err := st.ApproveCLIAccessGrant(adminCtx, staleGrant.ID, adminID, "grant-console-session"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale Resource-Service Grant approved: %v", err)
	}
	if err := st.ConsumeCLIAccessGrantNonce(adminCtx, grant.ID, "new-nonce-123456789", first.LegacyServiceID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale Resource-Service Grant established connection: %v", err)
	}
	if err := st.ValidateCLIAccessGrant(adminCtx, grant.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stale Resource-Service Grant kept connection: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO component_capabilities(component_id,type,status,legacy_service_id) VALUES($1,$2,$3,$4)`, first.ID, capabilityType, capabilityStatus, first.LegacyServiceID); err != nil {
		t.Fatalf("restore Resource-Service association: %v", err)
	}
	if _, err := st.SetResourceAccessPolicy(adminCtx, first.ID, adminID, "standard"); err != nil {
		t.Fatalf("restore Standard: %v", err)
	}
	if err := st.ValidateCLIAccessGrant(adminCtx, grant.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("policy change left Grant valid: %v", err)
	}
	if _, err := st.AddWorkspaceMember(ctx, adminWorkspace, adminID, "other-web-user"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetResourceAccessPolicy(adminCtx, first.ID, adminID, "protected"); err != nil {
		t.Fatal(err)
	}
	memberToken, err := st.CreateCLIToken(ctx, "member-device", "member-token-hash", otherID, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateCLIAccessGrant(otherCtx, memberToken, otherID, first.ID, first.LegacyServiceID, []byte(strings.Repeat("m", 32)), strings.Repeat("b", 64)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("member Grant crossed unselected Workspace: %v", err)
	}
	memberGrant, err := st.CreateCLIAccessGrant(adminCtx, memberToken, otherID, first.ID, first.LegacyServiceID, []byte(strings.Repeat("m", 32)), strings.Repeat("b", 64))
	if err != nil || memberGrant.WorkspaceID != adminWorkspace || memberGrant.UserID != otherID {
		t.Fatalf("member Grant in selected Workspace: %+v %v", memberGrant, err)
	}
	if _, err := st.ConfirmHTTPProfile(otherCtx, first.ID, first.LegacyServiceID, otherID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross user confirmed profile: %v", err)
	}
	if _, err := st.ConfirmHTTPProfile(adminCtx, first.ID, foreign[0].LegacyServiceID, adminID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("foreign Service confirmed: %v", err)
	}
	if _, err := st.ConfirmHTTPProfile(adminCtx, first.ID, second.LegacyServiceID, adminID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("same Workspace unrelated Service confirmed: %v", err)
	}
	profile, err := st.ConfirmHTTPProfile(adminCtx, first.ID, first.LegacyServiceID, adminID)
	if err != nil || profile.Revision != 1 || profile.ServiceID != first.LegacyServiceID || !profile.Enabled {
		t.Fatalf("profile: %+v %v", profile, err)
	}
	member, err := st.AddWorkspaceMember(ctx, adminWorkspace, adminID, "other-web-user")
	if err != nil || member.UserID != otherID || member.Role != "member" {
		t.Fatalf("add member: %+v %v", member, err)
	}
	if err := st.CreateSession(ctx, "member-session", "csrf", otherID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSessionWorkspace(ctx, "member-session", otherID, adminWorkspace); err != nil {
		t.Fatal(err)
	}
	memberSession, err := st.GetSession(ctx, "member-session")
	if err != nil || memberSession.User.WorkspaceID != adminWorkspace || memberSession.User.WorkspaceRole != "member" {
		t.Fatalf("member active Workspace: %+v %v", memberSession.User, err)
	}
	memberCtx := WithWorkspace(ctx, adminWorkspace)
	if _, _, err := st.GetApprovedHTTPProfile(memberCtx, first.ID); err != nil {
		t.Fatalf("member cannot open approved Resource: %v", err)
	}
	memberAuditID, err := st.CreateWebAccessAudit(memberCtx, otherID, first.ID, "")
	if err != nil {
		t.Fatalf("member cannot create Web Audit: %v", err)
	}
	if err := st.FinalizeWebAccessAudit(memberCtx, memberAuditID, "CLOSED", "test_complete", "", 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ConfirmHTTPProfile(memberCtx, first.ID, first.LegacyServiceID, otherID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("member changed Profile: %v", err)
	}
	if err := st.DisableHTTPProfile(memberCtx, first.ID, otherID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("member disabled Profile: %v", err)
	}
	if err := st.RemoveWorkspaceMember(ctx, adminWorkspace, adminID, otherID); err != nil {
		t.Fatal(err)
	}
	memberSession, err = st.GetSession(ctx, "member-session")
	if err != nil || memberSession.User.WorkspaceID != otherWorkspace || memberSession.User.WorkspaceRole != "owner" {
		t.Fatalf("removed member retained Workspace: %+v %v", memberSession.User, err)
	}
	if _, err := st.CreateWebAccessAudit(memberCtx, otherID, first.ID, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed member created Web Audit: %v", err)
	}
	ownedProfiles, err := st.ListHTTPProfiles(adminCtx)
	if err != nil || len(ownedProfiles) != 1 || ownedProfiles[0].ResourceID != first.ID {
		t.Fatalf("owner profile listing: %+v %v", ownedProfiles, err)
	}
	foreignProfiles, err := st.ListHTTPProfiles(otherCtx)
	if err != nil || len(foreignProfiles) != 0 {
		t.Fatalf("cross-user profile listing: %+v %v", foreignProfiles, err)
	}
	if _, _, err := st.GetApprovedHTTPProfile(otherCtx, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross user resolved profile: %v", err)
	}
	approved, service, err := st.GetApprovedHTTPProfile(adminCtx, first.ID)
	if err != nil || approved.Revision != 1 || service.ID != first.LegacyServiceID {
		t.Fatalf("approved profile: %+v %+v %v", approved, service, err)
	}
	target, err := st.GetWebAccessTarget(adminCtx, first.ID)
	if err != nil || target.ProfileRevision != approved.Revision || target.Policy.ResourceID != first.ID || target.Service.ID != service.ID || target.Service.RuntimeRef == nil || service.RuntimeRef == nil || *target.Service.RuntimeRef != *service.RuntimeRef {
		t.Fatalf("unexpected approved docker target: %v", err)
	}
	if _, err := st.GetWebAccessTarget(otherCtx, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross workspace web target: %v", err)
	}
	var visible int
	if err := st.pool.QueryRow(otherCtx, `SELECT count(*) FROM resource_http_profiles WHERE resource_id=$1`, first.ID).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("forced Profile RLS: count=%d err=%v", visible, err)
	}
	if _, err := st.CreateWebAccessAudit(otherCtx, otherID, first.ID, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross user created Audit: %v", err)
	}
	if _, err := st.CreateWebAccessAudit(adminCtx, otherID, first.ID, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("forged principal created Audit: %v", err)
	}
	auditID, err := st.CreateWebAccessAudit(adminCtx, adminID, first.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.pool.QueryRow(otherCtx, `SELECT count(*) FROM web_access_audits WHERE id=$1`, auditID).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("forced Audit RLS: count=%d err=%v", visible, err)
	}
	if err := st.ActivateWebAccessAudit(adminCtx, auditID, "ts-web-1"); err != nil {
		t.Fatal(err)
	}
	if err := st.FinalizeWebAccessAudit(adminCtx, auditID, "CLOSED", "peer_closed", "ts-web-1", 23, 42); err != nil {
		t.Fatal(err)
	}
	var status, resourceName string
	var up, down int64
	if err := pool.QueryRow(ctx, `SELECT status,resource_name,bytes_up,bytes_down FROM web_access_audits WHERE id=$1`, auditID).Scan(&status, &resourceName, &up, &down); err != nil || status != "CLOSED" || up != 23 || down != 42 {
		t.Fatalf("audit finalization: %s %q %d/%d %v", status, resourceName, up, down, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE component_placements SET endpoint_port=8181 WHERE legacy_service_id=$1`, first.LegacyServiceID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetWebAccessTarget(adminCtx, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("invalid web target: %v", err)
	}
	if _, _, err := st.GetApprovedHTTPProfile(adminCtx, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("changed target remained approved: %v", err)
	}
	if listed, err := st.ListHTTPProfiles(adminCtx); err != nil || len(listed) != 0 {
		t.Fatalf("changed target still advertised as Open: %+v %v", listed, err)
	}
	if _, err := st.CreateWebAccessAudit(adminCtx, adminID, first.ID, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("changed target created Audit: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE component_placements SET endpoint_port=8080 WHERE legacy_service_id=$1`, first.LegacyServiceID); err != nil {
		t.Fatal(err)
	}
	if err := st.DisableHTTPProfile(adminCtx, first.ID, adminID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.GetApprovedHTTPProfile(adminCtx, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled profile resolved: %v", err)
	}
	profile, err = st.ConfirmHTTPProfile(adminCtx, first.ID, first.LegacyServiceID, adminID)
	if err != nil || profile.Revision != 3 {
		t.Fatalf("reconfirmation revision: %+v %v", profile, err)
	}
	openAudit, err := st.CreateWebAccessAudit(adminCtx, adminID, first.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if count, err := st.ReconcileWebAccessAuditsAfterRestart(ctx); err != nil || count != 1 {
		t.Fatalf("reconcile: count=%d err=%v", count, err)
	}
	if err := pool.QueryRow(ctx, `SELECT status FROM web_access_audits WHERE id=$1`, openAudit).Scan(&status); err != nil || status != "LOST" {
		t.Fatalf("reconciled status: %q %v", status, err)
	}
	var legacyWebPlacement string
	if err := pool.QueryRow(ctx, `INSERT INTO web_access_audits
		(user_id,workspace_id,resource_id,resource_name,resource_slug,service_id,node_id,profile_revision,request_count)
		SELECT $1,p.workspace_id,c.id,c.name,c.slug,p.service_id,cp.node_id,p.revision,1
		FROM resource_http_profiles p JOIN components c ON c.id=p.resource_id
		JOIN component_placements cp ON cp.id=p.placement_id WHERE p.resource_id=$2
		RETURNING placement_id::text`, adminID, first.ID).Scan(&legacyWebPlacement); err != nil || legacyWebPlacement == "" {
		t.Fatalf("old Server Web Audit insert lost Placement: %q %v", legacyWebPlacement, err)
	}
	// A second Placement of the same Resource must inherit its policy and
	// cannot keep a Grant after it is moved to another Resource.
	if _, err := pool.Exec(ctx, `UPDATE component_placements SET component_id=$2 WHERE legacy_service_id=$1`, second.LegacyServiceID, first.ID); err != nil {
		t.Fatal(err)
	}
	if level, err := st.GetServiceAccessPolicy(adminCtx, second.LegacyServiceID); err != nil || level != "protected" {
		t.Fatalf("secondary Placement policy = %q, %v", level, err)
	}
	serviceIDs, err := st.ResourceServiceIDs(adminCtx, first.ID)
	if err != nil || len(serviceIDs) != 2 {
		t.Fatalf("secondary Placement not in revocation set: %v, %v", serviceIDs, err)
	}
	secondaryGrant, err := st.CreateCLIAccessGrant(adminCtx, tokenID, adminID, first.ID, second.LegacyServiceID, []byte(strings.Repeat("z", 32)), strings.Repeat("d", 64))
	if err != nil {
		t.Fatalf("secondary Placement Grant: %v", err)
	}
	if _, err := st.ApproveCLIAccessGrant(adminCtx, secondaryGrant.ID, adminID, "grant-console-session"); err != nil {
		t.Fatalf("secondary Placement approval: %v", err)
	}
	if err := st.ConsumeCLIAccessGrantNonce(adminCtx, secondaryGrant.ID, "secondary-nonce-123456789", second.LegacyServiceID); err != nil {
		t.Fatalf("secondary Placement nonce: %v", err)
	}
	var generation int64
	if err := pool.QueryRow(ctx, `SELECT target_generation FROM component_placements WHERE legacy_service_id=$1`, second.LegacyServiceID).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE component_placements SET endpoint_host='192.0.2.9' WHERE legacy_service_id=$1`, second.LegacyServiceID); err != nil {
		t.Fatal(err)
	}
	var updatedGeneration int64
	if err := pool.QueryRow(ctx, `SELECT target_generation FROM component_placements WHERE legacy_service_id=$1`, second.LegacyServiceID).Scan(&updatedGeneration); err != nil || updatedGeneration != generation+1 {
		t.Fatalf("target generation did not advance: %d -> %d, %v", generation, updatedGeneration, err)
	}
	if err := st.ValidateCLIAccessGrant(adminCtx, secondaryGrant.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("changed Placement kept Grant: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE component_placements SET component_id=$2 WHERE legacy_service_id=$1`, second.LegacyServiceID, second.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.ValidateCLIAccessGrant(adminCtx, secondaryGrant.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("moved Placement kept Grant: %v", err)
	}
	firstTarget, err := st.GetService(adminCtx, first.LegacyServiceID)
	if err != nil {
		t.Fatal(err)
	}
	tunnelAuditID, err := st.CreateTunnelAudit(adminCtx, tokenID, "ignored-name", domain.TunnelAuditInput{ServiceID: first.LegacyServiceID, Transport: "relay", LocalHost: "127.0.0.1", LocalPort: 31111, TargetHost: firstTarget.EndpointHost, TargetPort: firstTarget.EndpointPort})
	if err != nil {
		t.Fatalf("Resource-bound Tunnel Audit: %v", err)
	}
	var legacyTunnelPlacement string
	if err := pool.QueryRow(ctx, `INSERT INTO tunnel_audits
		(service_id,node_id,cli_token_id,user_name,transport_type,local_host,local_port,target_host,target_port,status,resource_id,resource_name,resource_slug,resource_action,user_id,workspace_id)
		VALUES($1,$2,$3,'legacy-cli','relay','127.0.0.1',31112,$4,$5,'CREATED',$6,$7,$8,'tcp',$9,$10)
		RETURNING placement_id::text`, first.LegacyServiceID, firstTarget.NodeID, tokenID, firstTarget.EndpointHost, firstTarget.EndpointPort, first.ID, first.Name, first.Slug, adminID, adminWorkspace).Scan(&legacyTunnelPlacement); err != nil || legacyTunnelPlacement == "" {
		t.Fatalf("old Server Tunnel Audit insert lost Placement: %q %v", legacyTunnelPlacement, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE users SET status='disabled' WHERE id=$1`, adminID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.GetApprovedHTTPProfile(adminCtx, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled owner retained HTTP access: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM component_placements WHERE legacy_service_id=$1`, first.LegacyServiceID); err != nil {
		t.Fatalf("Placement retirement blocked by Profile/Audit: %v", err)
	}
	if _, _, err := st.GetApprovedHTTPProfile(adminCtx, first.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("retired Placement retained Web access: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT status,resource_name FROM web_access_audits WHERE id=$1`, auditID).Scan(&status, &resourceName); err != nil || status != "CLOSED" || resourceName == "" {
		t.Fatalf("historical Web Audit lost after Service deletion: %q %q %v", status, resourceName, err)
	}
	var tunnelResourceID string
	if err := st.pool.QueryRow(adminCtx, `SELECT resource_id::text FROM tunnel_audits WHERE id=$1`, tunnelAuditID).Scan(&tunnelResourceID); err != nil || tunnelResourceID != first.ID {
		t.Fatalf("historical Tunnel Audit lost after endpoint deletion: %q %v", tunnelResourceID, err)
	}
	if err := st.pool.QueryRow(otherCtx, `SELECT resource_id::text FROM tunnel_audits WHERE id=$1`, tunnelAuditID).Scan(&tunnelResourceID); err == nil {
		t.Fatalf("cross-Workspace historical Tunnel Audit visible: %q", tunnelResourceID)
	}
}
