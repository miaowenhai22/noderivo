package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
	"github.com/miaonex/noderivo/server/internal/database"
	"github.com/miaonex/noderivo/server/internal/domain"
)

func TestAutomaticDockerTCPResourcesPreserveLegacyIdentity(t *testing.T) {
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
	node, err := st.CreateNode(ctx, domain.NodeInput{Name: "tcp-integration-node", Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	business, err := st.CreateBusiness(ctx, domain.BusinessInput{Name: "Orders", Slug: "orders"})
	if err != nil {
		t.Fatal(err)
	}
	firstID, secondID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	var candidateID, legacyID string
	if err := pool.QueryRow(ctx, `INSERT INTO service_candidates(node_id,discovery_key,suggested_name,type,runtime_type,runtime_ref,endpoint_type,endpoint_host,endpoint_port,status)
		VALUES($1,'compose:app:db','db','postgres','docker',$2,'docker','pg-1',5432,'RUNNING') RETURNING id::text`, node.ID, firstID).Scan(&candidateID); err != nil {
		t.Fatal(err)
	}
	legacyTarget, err := st.CreateService(ctx, domain.ServiceInput{NodeID: node.ID, Name: "db", Slug: "db", Type: "postgres", Status: "RUNNING", RuntimeType: "docker", RuntimeRef: &firstID, EndpointType: "docker", EndpointHost: "pg-1", EndpointPort: 5432})
	if err != nil {
		t.Fatal(err)
	}
	legacyID = legacyTarget.ID
	if _, err := pool.Exec(ctx, `UPDATE component_placements SET source='discovery',discovery_key='compose:app:db' WHERE legacy_service_id=$1`, legacyID); err != nil {
		t.Fatal(err)
	}
	classified, err := st.ClassifyServiceCandidate(ctx, candidateID, domain.CandidateClassificationInput{Mode: "new", Name: "Orders Database", Slug: "orders-db", Kind: "postgres", BusinessIDs: []string{business.ID}})
	if err != nil || classified.ID != legacyID {
		t.Fatalf("classify old PostgreSQL: %+v %v", classified, err)
	}
	tokenID, err := st.CreateCLIToken(ctx, "tcp-audit", "tcp-audit-hash", adminID, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	auditID, err := st.CreateTunnelAudit(ctx, tokenID, "admin", domain.TunnelAuditInput{ServiceID: legacyID, Transport: "relay", LocalHost: "127.0.0.1", LocalPort: 30123, TargetHost: "pg-1", TargetPort: 5432})
	if err != nil {
		t.Fatal(err)
	}

	base := time.Now().UTC().Truncate(time.Microsecond)
	report := func(id string, step int, containers ...protocol.Container) {
		t.Helper()
		_, err := st.ApplyReport(ctx, node.ID, protocol.Report{ProtocolVersion: protocol.Version, ReportID: id, AgentVersion: "test", SampledAt: base.Add(time.Duration(step) * time.Second),
			Docker: protocol.DockerModule{ModuleState: protocol.ModuleState{Success: true, Complete: true}, Data: &protocol.DockerSnapshot{Containers: containers}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	container := func(id, name, number string) protocol.Container {
		return protocol.Container{ContainerID: id, Name: name, Image: "postgres:17", State: "running", ComposeProject: "app", ComposeService: "db", ComposeNumber: number,
			Ports: []protocol.Port{{Protocol: "tcp", ContainerPort: 5432}}, TCPEndpoints: []protocol.TCPEndpoint{{Port: 8080, Source: "listening", Address: "0.0.0.0"}}, EndpointScan: "complete"}
	}
	report("first", 1, container(firstID, "pg-1", "1"))
	legacyResource, err := st.GetResource(ctx, legacyID)
	if err != nil || legacyResource.ID != legacyID || legacyResource.Name != "Orders Database" || len(legacyResource.Businesses) != 1 {
		t.Fatalf("legacy changed: %+v %v", legacyResource, err)
	}
	var auditServiceID, auditResourceID string
	if err := pool.QueryRow(ctx, `SELECT service_id::text,resource_id::text FROM tunnel_audits WHERE id=$1`, auditID).Scan(&auditServiceID, &auditResourceID); err != nil {
		t.Fatal(err)
	}
	if auditServiceID != legacyID || auditResourceID != legacyID {
		t.Fatalf("audit identity changed: %s %s", auditServiceID, auditResourceID)
	}
	items, err := st.ListResources(ctx, "", "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	var tcp domain.Component
	for _, item := range items {
		if item.Kind == "tcp" && item.TCPPort != nil && *item.TCPPort == 8080 {
			tcp = item
		}
	}
	if tcp.ID == "" || tcp.EndpointSource == nil || *tcp.EndpointSource != "listening" {
		t.Fatalf("unexposed TCP Resource missing: %+v", items)
	}
	if !tcp.AutoDiscovered {
		t.Fatal("new endpoint was not marked as automatically discovered")
	}
	var oldTable *string
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.services')::text`).Scan(&oldTable); err != nil || oldTable != nil {
		t.Fatalf("obsolete Service table is still present: %v %v", oldTable, err)
	}
	tcpService, err := st.GetService(ctx, tcp.LegacyServiceID)
	if err != nil || tcpService.Type != "tcp" {
		t.Fatalf("TCP backing Service: %+v %v", tcpService, err)
	}
	if err := st.ValidateDockerTunnelTarget(ctx, tcpService); err != nil {
		t.Fatalf("running discovered container rejected: %v", err)
	}
	tcpAuditID, err := st.CreateTunnelAudit(ctx, tokenID, "admin", domain.TunnelAuditInput{ServiceID: tcpService.ID, Transport: "relay", LocalHost: "127.0.0.1", LocalPort: 30124, TargetHost: "pg-1", TargetPort: 8080})
	if err != nil {
		t.Fatal(err)
	}
	var tcpAuditResource, tcpAuditAction string
	if err := pool.QueryRow(ctx, `SELECT resource_id::text,resource_action FROM tunnel_audits WHERE id=$1`, tcpAuditID).Scan(&tcpAuditResource, &tcpAuditAction); err != nil {
		t.Fatal(err)
	}
	if tcpAuditResource != tcp.ID || tcpAuditAction != "tcp" {
		t.Fatalf("TCP audit identity: %s %s", tcpAuditResource, tcpAuditAction)
	}
	if err := st.ArchiveResource(ctx, tcp.ID); !errors.Is(err, ErrAutoResourceArchive) {
		t.Fatalf("automatic Resource archived: %v", err)
	}
	var otherWorkspace string
	if err := pool.QueryRow(ctx, `WITH u AS (INSERT INTO users(username,password_hash,role) VALUES('other-user','test-hash','user') RETURNING id)
		INSERT INTO workspaces(owner_user_id,name) SELECT id,'Other' FROM u RETURNING id::text`).Scan(&otherWorkspace); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetResource(WithWorkspace(context.Background(), otherWorkspace), tcp.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace Resource read: %v", err)
	}
	if _, err := st.GetService(WithWorkspace(context.Background(), otherWorkspace), tcp.LegacyServiceID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Workspace tunnel Service read: %v", err)
	}
	trueValue := true
	if _, err := st.SetResourceFlags(ctx, tcp.ID, &trueValue, &trueValue); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateResource(ctx, tcp.ID, domain.ResourceInput{Name: "Admin Port", Slug: "admin-port", BusinessIDs: []string{}}); err != nil {
		t.Fatal(err)
	}
	oldStopped := container(firstID, "pg-1", "1")
	oldStopped.State = "exited"
	report("rebuild", 2, oldStopped, container(secondID, "pg-new", "1"))
	tcpAfter, err := st.GetResource(ctx, tcp.ID)
	if err != nil || !tcpAfter.Favorite || !tcpAfter.Hidden || tcpAfter.Name != "Admin Port" || tcpAfter.Placements[0].RuntimeRef == nil || *tcpAfter.Placements[0].RuntimeRef != secondID {
		t.Fatalf("rebuild lost user flags or runtime: %+v %v", tcpAfter, err)
	}
	// A failed Docker module is neither an empty snapshot nor evidence of removal.
	_, err = st.ApplyReport(ctx, node.ID, protocol.Report{ProtocolVersion: protocol.Version, ReportID: "docker-failed", AgentVersion: "test", SampledAt: base.Add(2500 * time.Millisecond),
		Docker: protocol.DockerModule{ModuleState: protocol.ModuleState{ErrorCode: "DOCKER_PERMISSION_DENIED"}}})
	if err != nil {
		t.Fatal(err)
	}
	stillHidden, err := st.GetResource(ctx, tcp.ID)
	if err != nil || !stillHidden.Hidden || stillHidden.DiscoveryState != "CURRENT" {
		t.Fatalf("Docker failure lost Resource: %+v %v", stillHidden, err)
	}
	legacy, err := st.GetResource(ctx, legacyID)
	if err != nil || legacy.ID != legacyID || legacy.Name != "Orders Database" || legacy.Placements[0].RuntimeRef == nil || *legacy.Placements[0].RuntimeRef != secondID {
		t.Fatalf("legacy rebind failed: %+v %v", legacy, err)
	}
	if _, err := st.SetResourceFlags(ctx, tcp.ID, nil, new(bool)); err != nil {
		t.Fatal(err)
	}
	restored, err := st.GetResource(ctx, tcp.ID)
	if err != nil || restored.Hidden || !restored.Favorite {
		t.Fatalf("restore flags: %+v %v", restored, err)
	}

	// Scaling invalidates the old singleton key and creates distinct replicas.
	report("replicas", 3, container(secondID, "pg-new", "1"), container(strings.Repeat("c", 64), "pg-2", "2"))
	oldService, err := st.GetService(ctx, legacyID)
	if err != nil || oldService.Status != "STOPPED" {
		t.Fatalf("ambiguous legacy target was not stopped: %+v %v", oldService, err)
	}
	var replicaCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM component_placements WHERE node_id=$1 AND discovery_key LIKE 'tcp:v1:compose:app:db:replica:%:5432'`, node.ID).Scan(&replicaCount); err != nil {
		t.Fatal(err)
	}
	if replicaCount != 2 {
		t.Fatalf("replicas merged: %d", replicaCount)
	}
	report("gone", 4)
	if _, err := st.GetResource(ctx, tcp.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("removed resource remained active: %v", err)
	}
	var archivedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT archived_at FROM components WHERE id=$1 AND managed_at IS NOT NULL AND discovery_state='MISSING'`, tcp.ID).Scan(&archivedAt); err != nil || archivedAt == nil {
		t.Fatalf("removed resource history missing: %v %v", archivedAt, err)
	}
	if err := st.ValidateDockerTunnelTarget(ctx, oldService); !errors.Is(err, ErrNotFound) {
		t.Fatalf("stopped container accepted: %v", err)
	}
}

func TestDockerResourceArchivesOnlyAfterConfirmedRemovalPostgres17(t *testing.T) {
	pool := newIntegrationDatabase(t)
	ctx := context.Background()
	if err := database.Migrate(ctx, pool, "admin", "test-hash"); err != nil {
		t.Fatal(err)
	}
	var workspaceID, ownerID string
	if err := pool.QueryRow(ctx, `SELECT w.id::text,u.id::text FROM workspaces w JOIN users u ON u.id=w.owner_user_id WHERE u.role='admin'`).Scan(&workspaceID, &ownerID); err != nil {
		t.Fatal(err)
	}
	ctx = WithWorkspace(ctx, workspaceID)
	st := NewPostgres(pool)
	node, err := st.CreateNode(ctx, domain.NodeInput{Name: "lifecycle-node", Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	firstID, secondID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	container := func(id, state string) protocol.Container {
		return protocol.Container{ContainerID: id, Name: "same-name", State: state, Image: "test-http",
			TCPEndpoints: []protocol.TCPEndpoint{{Port: 8080, Source: "listening", Address: "0.0.0.0", WebProtocol: "http/1.1"}}, EndpointScan: "complete"}
	}
	base := time.Now().UTC().Truncate(time.Microsecond)
	report := func(id string, step int, complete bool, containers ...protocol.Container) {
		t.Helper()
		if _, err := st.ApplyReport(ctx, node.ID, protocol.Report{ProtocolVersion: protocol.Version, ReportID: id, AgentVersion: "test", SampledAt: base.Add(time.Duration(step) * time.Second), Docker: protocol.DockerModule{ModuleState: protocol.ModuleState{Success: true, Complete: complete}, Data: &protocol.DockerSnapshot{Containers: containers}}}); err != nil {
			t.Fatal(err)
		}
	}
	report("initial", 1, true, container(firstID, "running"), container(secondID, "running"))
	key := func(id string) string { return "tcp:v1:container:" + id + ":8080" }
	var firstResource, secondResource string
	for _, pair := range []struct {
		key  string
		dest *string
	}{{key(firstID), &firstResource}, {key(secondID), &secondResource}} {
		if err := pool.QueryRow(ctx, `SELECT component_id::text FROM component_placements WHERE node_id=$1 AND discovery_key=$2`, node.ID, pair.key).Scan(pair.dest); err != nil {
			t.Fatal(err)
		}
	}
	if firstResource == secondResource {
		t.Fatal("same-name containers were merged")
	}
	if _, err := st.ConfirmHTTPProfile(ctx, firstResource, firstResource, ownerID); err != nil {
		t.Fatal(err)
	}
	business, err := st.CreateBusiness(ctx, domain.BusinessInput{Name: "Lifecycle", Slug: "lifecycle"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateResource(ctx, firstResource, domain.ResourceInput{Name: "same-name", Slug: endpointSlug(node.ID, key(firstID)), BusinessIDs: []string{business.ID}}); err != nil {
		t.Fatal(err)
	}
	tokenID, err := st.CreateCLIToken(ctx, "lifecycle-audit", "lifecycle-audit-hash", ownerID, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var serviceID string
	if err := pool.QueryRow(ctx, `SELECT legacy_service_id::text FROM component_placements WHERE component_id=$1`, firstResource).Scan(&serviceID); err != nil {
		t.Fatal(err)
	}
	auditID, err := st.CreateTunnelAudit(ctx, tokenID, "admin", domain.TunnelAuditInput{ServiceID: serviceID, Transport: "relay", LocalHost: "127.0.0.1", LocalPort: 30125, TargetHost: "same-name", TargetPort: 8080})
	if err != nil {
		t.Fatal(err)
	}
	report("partial", 2, false, container(secondID, "running"))
	if _, err := st.GetResource(ctx, firstResource); err != nil {
		t.Fatalf("partial inventory archived resource: %v", err)
	}
	if _, err := st.ApplyReport(ctx, node.ID, protocol.Report{ProtocolVersion: protocol.Version, ReportID: "failed", AgentVersion: "test", SampledAt: base.Add(3 * time.Second), Docker: protocol.DockerModule{ModuleState: protocol.ModuleState{ErrorCode: "DOCKER_PERMISSION_DENIED"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetResource(ctx, firstResource); err != nil {
		t.Fatalf("failed inventory archived resource: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE nodes SET last_seen_at=now()-interval '1 hour',docker_last_success_at=now()-interval '1 hour' WHERE id=$1`, node.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetResource(ctx, firstResource); err != nil {
		t.Fatalf("offline Agent archived resource: %v", err)
	}
	uncertain := container(firstID, "running")
	uncertain.TCPEndpoints = nil
	uncertain.EndpointScan = "failed"
	report("scan-failed", 4, true, uncertain, container(secondID, "running"))
	resource, err := st.GetResource(ctx, firstResource)
	if err != nil || resource.DiscoveryState != "CURRENT" || resource.Placements[0].Status != "UNKNOWN" {
		t.Fatalf("incomplete endpoint scan misclassified: %+v %v", resource, err)
	}
	stopped := container(firstID, "exited")
	stopped.TCPEndpoints = nil
	report("stopped", 5, true, stopped, container(secondID, "running"))
	resource, err = st.GetResource(ctx, firstResource)
	if err != nil || resource.DiscoveryState != "CURRENT" || resource.Placements[0].Status != "STOPPED" {
		t.Fatalf("existing stopped container misclassified: %+v %v", resource, err)
	}
	report("removed", 6, true, container(secondID, "running"))
	if _, err := st.GetResource(ctx, firstResource); !errors.Is(err, ErrNotFound) {
		t.Fatalf("confirmed removal remained active: %v", err)
	}
	if _, err := st.GetResource(ctx, secondResource); err != nil {
		t.Fatalf("same-name live resource archived: %v", err)
	}
	items, err := st.ListResources(ctx, "", "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.ID == firstResource {
			t.Fatal("archived resource remained in default list")
		}
	}
	var archivedAt *time.Time
	var placementCount, profileCount, businessCount, auditCount int
	if err := pool.QueryRow(ctx, `SELECT archived_at,(SELECT count(*) FROM component_placements WHERE component_id=c.id),(SELECT count(*) FROM resource_http_profiles WHERE resource_id=c.id),(SELECT count(*) FROM business_component_links WHERE component_id=c.id),(SELECT count(*) FROM tunnel_audits WHERE resource_id=c.id AND id=$2) FROM components c WHERE id=$1 AND managed_at IS NOT NULL`, firstResource, auditID).Scan(&archivedAt, &placementCount, &profileCount, &businessCount, &auditCount); err != nil || archivedAt == nil || placementCount != 1 || profileCount != 1 || businessCount != 1 || auditCount != 1 {
		t.Fatalf("history lost: archived=%v placements=%d profiles=%d businesses=%d audits=%d error=%v", archivedAt, placementCount, profileCount, businessCount, auditCount, err)
	}
	report("returned", 7, true, container(firstID, "running"), container(secondID, "running"))
	if _, err := st.GetResource(ctx, firstResource); err != nil {
		t.Fatalf("same identity was not restored: %v", err)
	}
	if _, _, err := st.GetApprovedHTTPProfile(ctx, firstResource); err != nil {
		t.Fatalf("restored identity lost approved profile: %v", err)
	}
}
