package store

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/miaonex/noderivo/internal/protocol"
	"github.com/miaonex/noderivo/server/internal/database"
	"github.com/miaonex/noderivo/server/internal/domain"
)

func TestPostgresServiceLifecycleIntegration(t *testing.T) {
	pool := newIntegrationDatabase(t)
	ctx := context.Background()

	var migrationsTable *string
	if err := pool.QueryRow(ctx, `SELECT to_regclass('public.schema_migrations')::text`).Scan(&migrationsTable); err != nil {
		t.Fatalf("inspect empty database: %v", err)
	}
	if migrationsTable != nil {
		t.Fatalf("test database was not empty: found %s", *migrationsTable)
	}
	if err := database.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate empty database: %v", err)
	}
	if err := database.Migrate(ctx, pool); err != nil {
		t.Fatalf("repeat migrations: %v", err)
	}
	if err := BootstrapAdmin(ctx, pool, "admin", "integration-bcrypt-placeholder"); err != nil {
		t.Fatalf("bootstrap admin: %v", err)
	}
	var adminID string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM users WHERE role='admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	var adminWorkspaceID string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM workspaces WHERE owner_user_id=$1`, adminID).Scan(&adminWorkspaceID); err != nil {
		t.Fatal(err)
	}
	ctx = WithWorkspace(ctx, adminWorkspaceID)
	var migrationCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&migrationCount); err != nil {
		t.Fatalf("count migrations: %v", err)
	}
	if migrationCount != 1 {
		t.Fatalf("applied migrations=%d, want 1", migrationCount)
	}

	store := NewPostgres(pool)
	node, err := store.CreateNode(ctx, domain.NodeInput{
		Name:           "integration-node",
		Criticality:    "NORMAL",
		ProtectionMode: "AUTO",
		ManualRoles:    []string{},
		RoleOverrides:  map[string]string{},
	})
	if err != nil {
		t.Fatalf("create node: %v", err)
	}
	firstObserved := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Microsecond)
	secondObserved := firstObserved.Add(time.Minute)
	firstAddress := protocol.NetworkAddress{Address: "10.0.1.8", Prefix: 24, Family: "ipv4"}
	inventory := protocol.Inventory{Hostname: "host-a", MachineID: "0123456789abcdef0123456789abcdef", OS: "Test Linux", OSVersion: "3", Architecture: "amd64", CPUCores: 2, MemoryTotal: 2 << 30, Interfaces: []protocol.NetworkInterface{{Name: "eth0", State: "up", DefaultRoute: true, Addresses: []protocol.NetworkAddress{firstAddress}}}, PrimaryLocalAddress: &firstAddress}
	if err := store.ApplyInventory(ctx, node.ID, "0.1.6", inventory, firstObserved); err != nil {
		t.Fatalf("apply initial inventory: %v", err)
	}
	if err := store.ApplyInventory(ctx, node.ID, "0.1.6", inventory, secondObserved); err != nil {
		t.Fatalf("refresh unchanged inventory: %v", err)
	}
	refreshed, err := store.GetNode(ctx, node.ID)
	if err != nil || refreshed.LocalNetwork.ObservedAt == nil || !refreshed.LocalNetwork.ObservedAt.Equal(secondObserved) || refreshed.LocalNetwork.ChangedAt == nil || !refreshed.LocalNetwork.ChangedAt.Equal(firstObserved) {
		t.Fatalf("unchanged inventory freshness = %#v, err=%v", refreshed.LocalNetwork, err)
	}
	snapshotObserved := secondObserved.Add(30 * time.Second)
	inventory.Interfaces = append(inventory.Interfaces, protocol.NetworkInterface{Name: "docker0", State: "up", Addresses: []protocol.NetworkAddress{{Address: "172.17.0.1", Prefix: 16, Family: "ipv4"}}})
	if err := store.ApplyInventory(ctx, node.ID, "0.1.6", inventory, snapshotObserved); err != nil {
		t.Fatalf("apply changed interface snapshot: %v", err)
	}
	snapshotChanged, err := store.GetNode(ctx, node.ID)
	if err != nil || snapshotChanged.LocalNetwork.ChangedAt == nil || !snapshotChanged.LocalNetwork.ChangedAt.Equal(firstObserved) || snapshotChanged.LocalNetwork.SnapshotChangedAt == nil || !snapshotChanged.LocalNetwork.SnapshotChangedAt.Equal(snapshotObserved) {
		t.Fatalf("interface change reset primary freshness: %#v, err=%v", snapshotChanged.LocalNetwork, err)
	}
	changedAddress := protocol.NetworkAddress{Address: "10.0.1.9", Prefix: 24, Family: "ipv4"}
	inventory.Interfaces[0].Addresses = []protocol.NetworkAddress{changedAddress}
	inventory.PrimaryLocalAddress = &changedAddress
	thirdObserved := secondObserved.Add(time.Minute)
	if err := store.ApplyInventory(ctx, node.ID, "0.1.6", inventory, thirdObserved); err != nil {
		t.Fatalf("apply changed inventory: %v", err)
	}
	changed, err := store.GetNode(ctx, node.ID)
	if err != nil || changed.LocalNetwork.PrimaryAddress == nil || changed.LocalNetwork.PrimaryAddress.Address != "10.0.1.9" || changed.LocalNetwork.ChangedAt == nil || !changed.LocalNetwork.ChangedAt.Equal(thirdObserved) {
		t.Fatalf("changed inventory freshness = %#v, err=%v", changed.LocalNetwork, err)
	}
	if err := store.ObserveNodeSource(ctx, node.ID, "203.0.113.42", firstObserved); err != nil {
		t.Fatalf("observe source: %v", err)
	}
	if err := store.ObserveNodeSource(ctx, node.ID, "203.0.113.42", secondObserved); err != nil {
		t.Fatalf("refresh source: %v", err)
	}
	observed, err := store.GetNode(ctx, node.ID)
	if err != nil || observed.ObservedSource == nil || !observed.ObservedSource.ObservedAt.Equal(secondObserved) || !observed.ObservedSource.ChangedAt.Equal(firstObserved) {
		t.Fatalf("source freshness = %#v, err=%v", observed.ObservedSource, err)
	}
	for label, selector := range map[string]string{"id": node.ID, "name": node.Name} {
		selected, err := store.GetNodeBySelector(ctx, selector)
		if err != nil || selected.ID != node.ID {
			t.Fatalf("select node by %s: node=%#v err=%v", label, selected, err)
		}
	}
	business, err := store.CreateBusiness(ctx, domain.BusinessInput{Slug: "integration", Name: "Integration"})
	if err != nil {
		t.Fatalf("create business: %v", err)
	}

	runtimeRef := "postgresql.service"
	created, err := store.CreateService(ctx, domain.ServiceInput{
		BusinessID:   &business.ID,
		NodeID:       node.ID,
		Name:         "manual-postgres",
		Slug:         "manual-postgres",
		Type:         "postgres",
		Status:       "RUNNING",
		RuntimeType:  "systemd",
		RuntimeRef:   &runtimeRef,
		EndpointType: "host",
		EndpointHost: "127.0.0.1",
		EndpointPort: 15432,
	})
	if err != nil {
		t.Fatalf("create service: %v", err)
	}
	assertService(t, created, business.ID, business.Slug, node.ID, "manual-postgres", "manual-postgres", "systemd", runtimeRef, "host", "127.0.0.1", 15432, "RUNNING")

	firstSample := time.Now().UTC().Add(-time.Second)
	// Keep the pre-0.2.2 Candidate classification contract covered with
	// explicit legacy discovery fixtures. New reports use the unified endpoint
	// reconciler and are tested separately below.
	applyLegacyReport := func(report protocol.Report) (bool, error) {
		accepted, err := store.ApplyReport(ctx, node.ID, report)
		if err != nil || !accepted {
			return accepted, err
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			return false, err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := reconcileDockerServices(ctx, tx, node.ID, report.Docker); err != nil {
			return false, err
		}
		return accepted, tx.Commit(ctx)
	}
	firstContainerID := strings.Repeat("a", 64)
	firstReport := dockerReport("report-integration-first", firstSample, firstContainerID, "running")
	if accepted, err := applyLegacyReport(firstReport); err != nil {
		t.Fatalf("create candidate from report: %v", err)
	} else if !accepted {
		t.Fatal("first report was not accepted")
	}
	if accepted, err := applyLegacyReport(firstReport); err != nil {
		t.Fatalf("repeat identical report: %v", err)
	} else if accepted {
		t.Fatal("identical report was accepted twice")
	}
	ssh := findSSHService(t, store, ctx, node.ID)
	if ssh.Name != domain.SSHServiceName || ssh.Slug != domain.SSHServiceSlug || ssh.Source != domain.SSHServiceSource || ssh.Status != "UNKNOWN" || ssh.RuntimeType != "systemd" || ssh.EndpointType != "host" || ssh.EndpointHost != domain.SSHServiceHost || ssh.EndpointPort != domain.SSHServicePort {
		t.Fatalf("unexpected built-in SSH service: %#v", ssh)
	}
	readSSH, err := store.GetService(ctx, ssh.ID)
	if err != nil || readSSH.ID != ssh.ID {
		t.Fatalf("get built-in SSH service: service=%#v err=%v", readSSH, err)
	}
	selectedSSH, err := store.GetServiceBySelector(ctx, node.Name+":ssh")
	if err != nil || selectedSSH.ID != ssh.ID {
		t.Fatalf("select built-in SSH service: service=%#v err=%v", selectedSSH, err)
	}
	if _, err := store.GetServiceBySelector(ctx, "127.0.0.1:22"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("arbitrary host:port selector error=%v, want not found", err)
	}
	secondNode, err := store.CreateNode(ctx, domain.NodeInput{Name: "integration-node-two", Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}})
	if err != nil {
		t.Fatalf("create second node: %v", err)
	}
	if err := store.TouchNode(ctx, secondNode.ID, "integration-test"); err != nil {
		t.Fatalf("create second built-in SSH Resource: %v", err)
	}
	if err := store.ObserveNodeSource(ctx, secondNode.ID, "203.0.113.42", thirdObserved); err != nil {
		t.Fatalf("shared NAT source on second node: %v", err)
	}
	secondObservedNode, err := store.GetNode(ctx, secondNode.ID)
	if err != nil || secondObservedNode.ObservedSource == nil || secondObservedNode.ObservedSource.Address != observed.ObservedSource.Address || secondObservedNode.ID == observed.ID {
		t.Fatalf("shared NAT changed identity: first=%#v second=%#v err=%v", observed.ObservedSource, secondObservedNode.ObservedSource, err)
	}
	secondSSH := findSSHService(t, store, ctx, secondNode.ID)
	if secondSSH.ID == ssh.ID {
		t.Fatal("two Nodes shared one SSH identity")
	}
	firstSSHResource, err := store.GetResource(ctx, ssh.ID)
	if err != nil {
		t.Fatalf("read first SSH Resource: %v", err)
	}
	secondSSHResource, err := store.GetResource(ctx, secondSSH.ID)
	if err != nil {
		t.Fatalf("read second SSH Resource: %v", err)
	}
	if firstSSHResource.Slug == secondSSHResource.Slug {
		t.Fatalf("built-in SSH Resource slugs are ambiguous: %q", firstSSHResource.Slug)
	}
	if err := store.TouchNode(ctx, secondNode.ID, "integration-test"); err != nil {
		t.Fatalf("heartbeat overwrote managed SSH identity: %v", err)
	}
	preservedSecondSSH, err := store.GetResource(ctx, secondSSH.ID)
	if err != nil || preservedSecondSSH.Slug != secondSSHResource.Slug {
		t.Fatalf("heartbeat changed managed Resource identity: before=%#v after=%#v err=%v", secondSSHResource, preservedSecondSSH, err)
	}
	firstCandidates, err := store.ListServiceCandidates(ctx, "PENDING")
	if err != nil {
		t.Fatalf("list created candidate: %v", err)
	}
	if len(firstCandidates) != 1 {
		t.Fatalf("pending candidates=%d, want 1", len(firstCandidates))
	}
	firstCandidate := firstCandidates[0]
	if firstCandidate.DiscoveryKey != "compose:integration:db" || firstCandidate.RuntimeRef == nil || *firstCandidate.RuntimeRef != firstContainerID || firstCandidate.Status != "RUNNING" {
		t.Fatalf("unexpected created candidate: %#v", firstCandidate)
	}

	secondContainerID := strings.Repeat("b", 64)
	if accepted, err := applyLegacyReport(dockerReport("report-integration-second", firstSample.Add(time.Second), secondContainerID, "exited")); err != nil {
		t.Fatalf("upsert candidate from report: %v", err)
	} else if !accepted {
		t.Fatal("second report was not accepted")
	}
	if repeated := findSSHService(t, store, ctx, node.ID); repeated.ID != ssh.ID {
		t.Fatalf("SSH service was duplicated: first=%s repeated=%s", ssh.ID, repeated.ID)
	}
	if err := store.TouchNode(ctx, node.ID, "integration-test"); err != nil {
		t.Fatalf("touch node: %v", err)
	}
	if err := store.TouchNode(ctx, node.ID, "integration-test"); err != nil {
		t.Fatalf("repeat heartbeat: %v", err)
	}
	if repeated := findSSHService(t, store, ctx, node.ID); repeated.ID != ssh.ID {
		t.Fatalf("heartbeat duplicated SSH service: first=%s repeated=%s", ssh.ID, repeated.ID)
	}
	updatedCandidates, err := store.ListServiceCandidates(ctx, "PENDING")
	if err != nil {
		t.Fatalf("list updated candidate: %v", err)
	}
	if len(updatedCandidates) != 1 {
		t.Fatalf("pending candidates after upsert=%d, want 1", len(updatedCandidates))
	}
	updatedCandidate := updatedCandidates[0]
	if updatedCandidate.ID != firstCandidate.ID || updatedCandidate.RuntimeRef == nil || *updatedCandidate.RuntimeRef != secondContainerID || updatedCandidate.Status != "STOPPED" {
		t.Fatalf("candidate was not updated in place: %#v", updatedCandidate)
	}

	sharedBusiness, err := store.CreateBusiness(ctx, domain.BusinessInput{Slug: "shared-consumer", Name: "Shared Consumer"})
	if err != nil {
		t.Fatalf("create shared business: %v", err)
	}
	classified, err := store.ClassifyServiceCandidate(ctx, updatedCandidate.ID, domain.CandidateClassificationInput{
		Mode: "new", Name: "production-db", Slug: "production-db", Kind: "postgres",
		BusinessIDs: []string{business.ID, sharedBusiness.ID},
	})
	if err != nil {
		t.Fatalf("classify candidate as new component: %v", err)
	}
	if classified.Name != "production-db" || classified.Name == updatedCandidate.SuggestedName || classified.Kind != "postgres" || len(classified.Capabilities) != 1 || classified.Capabilities[0].Type != "postgres" || len(classified.Placements) != 1 || classified.Placements[0].NodeID != node.ID {
		t.Fatalf("classification did not create requested model: %#v", classified)
	}
	published, err := store.GetService(ctx, classified.Placements[0].LegacyServiceID)
	if err != nil {
		t.Fatalf("read classified backing service: %v", err)
	}
	assertService(t, published, business.ID, business.Slug, node.ID, "production-db", "production-db", "docker", secondContainerID, "docker", "integration-postgres", 5432, "STOPPED")

	readBack, err := store.GetService(ctx, published.ID)
	if err != nil {
		t.Fatalf("read published service: %v", err)
	}
	assertService(t, readBack, business.ID, business.Slug, node.ID, "production-db", "production-db", "docker", secondContainerID, "docker", "integration-postgres", 5432, "STOPPED")
	if _, err := pool.Exec(ctx, `UPDATE component_placements SET status='RUNNING',updated_at=now() WHERE legacy_service_id=$1`, published.ID); err != nil {
		t.Fatalf("make shared component connectable: %v", err)
	}

	firstComponents, err := store.ListBusinessComponents(ctx, business.ID)
	if err != nil {
		t.Fatalf("list owner components: %v", err)
	}
	sharedComponents, err := store.ListBusinessComponents(ctx, sharedBusiness.ID)
	if err != nil {
		t.Fatalf("list shared components: %v", err)
	}
	if len(sharedComponents) != 1 || sharedComponents[0].ID != classified.ID {
		t.Fatalf("shared component visibility owner=%#v shared=%#v", firstComponents, sharedComponents)
	}
	ownerResolution, err := store.ResolveCapability(ctx, business.Slug, published.Slug, "postgres")
	if err != nil {
		t.Fatalf("resolve owner capability: %v", err)
	}
	sharedResolution, err := store.ResolveCapability(ctx, sharedBusiness.Slug, published.Slug, "postgres")
	if err != nil {
		t.Fatalf("resolve shared capability: %v", err)
	}
	if ownerResolution.Component.ID != sharedResolution.Component.ID || ownerResolution.Placement.ID != sharedResolution.Placement.ID || ownerResolution.Capability.ID != sharedResolution.Capability.ID || ownerResolution.Placement.EndpointHost != sharedResolution.Placement.EndpointHost {
		t.Fatalf("shared resolution duplicated resource: owner=%#v shared=%#v", ownerResolution, sharedResolution)
	}
	if err := store.ReplaceServiceBusinessLinks(ctx, published.ID, []domain.BusinessServiceLink{{BusinessID: sharedBusiness.ID, RelationType: "owner", IsPrimary: true}}); err != nil {
		t.Fatalf("unlink owner business: %v", err)
	}
	firstComponents, err = store.ListBusinessComponents(ctx, business.ID)
	if err != nil {
		t.Fatalf("list components after unlink: %v", err)
	}
	sharedComponents, err = store.ListBusinessComponents(ctx, sharedBusiness.ID)
	if err != nil || len(sharedComponents) != 1 || sharedComponents[0].ID != classified.ID {
		t.Fatalf("shared component lost after unlink: %#v %v", sharedComponents, err)
	}
	for _, component := range firstComponents {
		if component.ID == classified.ID {
			t.Fatalf("unlinked business still sees component: %#v", component)
		}
	}
	classifiedCandidates, err := store.ListServiceCandidates(ctx, "CLASSIFIED")
	if err != nil {
		t.Fatalf("list classified candidate: %v", err)
	}
	if len(classifiedCandidates) != 1 || classifiedCandidates[0].ID != updatedCandidate.ID || classifiedCandidates[0].ClassifiedComponentID == nil || *classifiedCandidates[0].ClassifiedComponentID != classified.ID {
		t.Fatalf("classified candidates=%#v", classifiedCandidates)
	}
	if pending, err := store.ListServiceCandidates(ctx, "PENDING"); err != nil || len(pending) != 0 {
		t.Fatalf("classified candidate remains pending: %#v %v", pending, err)
	}

	// Discovery may attach another runtime evidence to the same Resource. The
	// capability-backed Placement remains deterministic for safe connection.
	thirdSample := firstSample.Add(2 * time.Second)
	if accepted, err := applyLegacyReport(dockerReportNamed("report-existing", thirdSample, strings.Repeat("c", 64), "running", "integration-postgres-replica", "db-replica")); err != nil || !accepted {
		t.Fatalf("create existing-component candidate: accepted=%t err=%v", accepted, err)
	}
	pending, err := store.ListServiceCandidates(ctx, "PENDING")
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending existing candidate=%#v err=%v", pending, err)
	}
	attached, err := store.ClassifyServiceCandidate(ctx, pending[0].ID, domain.CandidateClassificationInput{Mode: "existing", ComponentID: classified.ID, BusinessIDs: []string{sharedBusiness.ID}})
	if err != nil {
		t.Fatalf("classify candidate into existing component: %v", err)
	}
	if attached.ID != classified.ID || len(attached.Capabilities) != 1 || len(attached.Placements) != 2 {
		t.Fatalf("existing classification duplicated capability or lost placement: %#v", attached)
	}
	attachedResolution, err := store.ResolveResourceCapability(ctx, "", attached.Slug, "postgres")
	if err != nil || attachedResolution.Capability.Status != "AVAILABLE" || attachedResolution.Placement.Status != "RUNNING" || attachedResolution.Placement.LegacyServiceID == "" {
		t.Fatalf("attached Resource resolved unsafe placement: resource=%#v resolution=%#v err=%v", attached, attachedResolution, err)
	}

	// An old ignored Candidate migrates to a hidden managed Resource when
	// generic endpoint discovery sees it again.
	if accepted, err := applyLegacyReport(dockerReportNamed("report-ignore", thirdSample.Add(time.Second), strings.Repeat("d", 64), "running", "ignored-postgres", "db-ignore")); err != nil || !accepted {
		t.Fatalf("create ignored candidate: accepted=%t err=%v", accepted, err)
	}
	pending, _ = store.ListServiceCandidates(ctx, "PENDING")
	if len(pending) != 1 {
		t.Fatalf("pending ignore candidate=%#v", pending)
	}
	ignoredID := pending[0].ID
	if ignored, err := store.IgnoreServiceCandidate(ctx, ignoredID); err != nil || ignored.State != "IGNORED" {
		t.Fatalf("ignore candidate=%#v err=%v", ignored, err)
	}
	if accepted, err := applyLegacyReport(dockerReportNamed("report-ignore-repeat", thirdSample.Add(2*time.Second), strings.Repeat("e", 64), "running", "ignored-postgres", "db-ignore")); err != nil || !accepted {
		t.Fatalf("repeat ignored discovery: accepted=%t err=%v", accepted, err)
	}
	if pending, err := store.ListServiceCandidates(ctx, "PENDING"); err != nil || len(pending) != 0 {
		t.Fatalf("ignored candidate returned to pending: %#v %v", pending, err)
	}
	migratedIgnored, err := store.GetServiceCandidate(ctx, ignoredID)
	if err != nil || migratedIgnored.State != "CLASSIFIED" || migratedIgnored.ClassifiedComponentID == nil {
		t.Fatalf("ignored Candidate was not migrated: %#v err=%v", migratedIgnored, err)
	}
	hiddenResource, err := store.GetResource(ctx, *migratedIgnored.ClassifiedComponentID)
	if err != nil || !hiddenResource.Hidden {
		t.Fatalf("ignored Resource is not hidden: %#v err=%v", hiddenResource, err)
	}
	visible := false
	if restored, err := store.SetResourceFlags(ctx, hiddenResource.ID, nil, &visible); err != nil || restored.Hidden {
		t.Fatalf("restore hidden Resource: %#v err=%v", restored, err)
	}

	// Invalid associations must roll back Candidate and Component mutations.
	if accepted, err := applyLegacyReport(dockerReportNamed("report-atomic", thirdSample.Add(3*time.Second), strings.Repeat("f", 64), "running", "atomic-postgres", "db-atomic")); err != nil || !accepted {
		t.Fatalf("create atomicity candidate: accepted=%t err=%v", accepted, err)
	}
	pending, _ = store.ListServiceCandidates(ctx, "PENDING")
	if len(pending) != 1 {
		t.Fatalf("pending atomicity candidate=%#v", pending)
	}
	atomicCandidate := pending[0]
	if _, err := store.ClassifyServiceCandidate(ctx, atomicCandidate.ID, domain.CandidateClassificationInput{Mode: "new", Name: "must-not-exist", Slug: "must-not-exist", Kind: "postgres", BusinessIDs: []string{"00000000-0000-0000-0000-000000000999"}}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("atomic classification error=%v, want not found", err)
	}
	readAtomic, err := store.GetServiceCandidate(ctx, atomicCandidate.ID)
	if err != nil || readAtomic.State != "PENDING" || readAtomic.ClassifiedComponentID != nil {
		t.Fatalf("classification was not atomic: candidate=%#v err=%v", readAtomic, err)
	}
	standalone, err := store.ClassifyServiceCandidate(ctx, atomicCandidate.ID, domain.CandidateClassificationInput{Mode: "new", Name: "standalone-db", Slug: "standalone-db", Kind: "postgres"})
	if err != nil {
		t.Fatalf("classify standalone resource without business: %v", err)
	}
	var standaloneBusinessID *string
	var standaloneLinks int
	if err := pool.QueryRow(ctx, `SELECT business_id::text FROM business_component_links WHERE component_id=$1 AND is_primary`, standalone.ID).Scan(&standaloneBusinessID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read standalone resource business: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM business_component_links WHERE component_id=$1`, standalone.ID).Scan(&standaloneLinks); err != nil {
		t.Fatalf("count standalone resource links: %v", err)
	}
	if standaloneBusinessID != nil || standaloneLinks != 0 {
		t.Fatalf("standalone resource unexpectedly linked: business=%v links=%d", standaloneBusinessID, standaloneLinks)
	}
	standalone, err = store.UpdateResource(ctx, standalone.ID, domain.ResourceInput{Name: "Standalone Database", Slug: "standalone-database", BusinessIDs: []string{business.ID, sharedBusiness.ID}})
	if err != nil || standalone.Name != "Standalone Database" || len(standalone.Businesses) != 2 {
		t.Fatalf("update standalone Resource: resource=%#v err=%v", standalone, err)
	}
	if _, err := store.ReplaceResourceBusinesses(ctx, standalone.ID, []string{sharedBusiness.ID}); err != nil {
		t.Fatalf("unlink Resource business: %v", err)
	}
	if ownerItems, err := store.ListResources(ctx, "", business.ID, "", false); err != nil || containsComponent(ownerItems, standalone.ID) {
		t.Fatalf("unlinked business still contains Resource: %#v err=%v", ownerItems, err)
	}
	if sharedItems, err := store.ListResources(ctx, "", sharedBusiness.ID, "", false); err != nil || !containsComponent(sharedItems, standalone.ID) {
		t.Fatalf("shared business lost Resource: %#v err=%v", sharedItems, err)
	}
	disposableBusiness, err := store.CreateBusiness(ctx, domain.BusinessInput{Slug: "disposable", Name: "Disposable"})
	if err != nil {
		t.Fatalf("create disposable business: %v", err)
	}
	if _, err := store.ReplaceResourceBusinesses(ctx, standalone.ID, []string{sharedBusiness.ID, disposableBusiness.ID}); err != nil {
		t.Fatalf("link disposable business: %v", err)
	}
	// A bulk membership edit is incremental and idempotent, even when the resource is shared.
	for _, linked := range []bool{true, true, false, false} {
		resource, err := store.SetResourceBusiness(ctx, standalone.ID, business.ID, linked)
		if err != nil || len(resource.Businesses) < 2 || resource.Businesses[0].ID != sharedBusiness.ID {
			t.Fatalf("incremental link disturbed primary business: %#v, %v", resource, err)
		}
		found := false
		for _, b := range resource.Businesses {
			if b.ID == business.ID {
				found = true
			}
		}
		if found != linked {
			t.Fatal("unexpected membership after incremental link")
		}
	}
	if _, err := store.SetResourceBusiness(ctx, standalone.ID, sharedBusiness.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT business_id::text FROM business_component_links WHERE component_id=$1 AND is_primary`, standalone.ID).Scan(&standaloneBusinessID); err != nil || standaloneBusinessID == nil || *standaloneBusinessID != disposableBusiness.ID {
		t.Fatalf("remaining business not promoted: %v %v", standaloneBusinessID, err)
	}
	if _, err := store.SetResourceBusiness(ctx, standalone.ID, sharedBusiness.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteBusiness(ctx, disposableBusiness.Slug); err != nil {
		t.Fatalf("delete disposable business: %v", err)
	}
	preserved, err := store.GetResource(ctx, standalone.ID)
	if err != nil || len(preserved.Businesses) != 1 || preserved.Businesses[0].ID != sharedBusiness.ID {
		t.Fatalf("business delete damaged shared Resource: %#v err=%v", preserved, err)
	}
	lifecycleTokenID, err := store.CreateCLIToken(ctx, "resource-lifecycle", "resource-lifecycle-token-hash", adminID, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("create lifecycle CLI token: %v", err)
	}
	lifecycleAuditID, err := store.CreateTunnelAudit(ctx, lifecycleTokenID, "integration", domain.TunnelAuditInput{ServiceID: standalone.LegacyServiceID, Transport: "relay", LocalHost: "127.0.0.1", LocalPort: 31000, TargetHost: "127.0.0.1", TargetPort: 5432, ClientVersion: "integration-test"})
	if err != nil {
		t.Fatalf("create Resource audit: %v", err)
	}
	if err := store.UpdateTunnelAudit(ctx, lifecycleAuditID, lifecycleTokenID, "CONNECTING", nil); err != nil {
		t.Fatalf("connect Resource audit: %v", err)
	}
	auditFailure := "qualification_complete"
	if err := store.UpdateTunnelAudit(ctx, lifecycleAuditID, lifecycleTokenID, "FAILED", &auditFailure); err != nil {
		t.Fatalf("finalize Resource audit: %v", err)
	}
	if err := store.ArchiveResource(ctx, standalone.ID); err != nil {
		t.Fatalf("archive Resource: %v", err)
	}
	if _, err := store.GetResource(ctx, standalone.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("archived Resource remains visible: %v", err)
	}
	rediscovered, err := store.GetServiceCandidate(ctx, atomicCandidate.ID)
	if err != nil || rediscovered.State != "PENDING" || rediscovered.ClassifiedComponentID != nil {
		t.Fatalf("archive did not restore Discovery pending: %#v err=%v", rediscovered, err)
	}
	var auditResourceID, auditName, auditSlug string
	if err := pool.QueryRow(ctx, `SELECT resource_id::text,resource_name,resource_slug FROM tunnel_audits WHERE id=$1`, lifecycleAuditID).Scan(&auditResourceID, &auditName, &auditSlug); err != nil {
		t.Fatalf("read historical Resource audit: %v", err)
	}
	if auditResourceID != standalone.ID || auditName != "Standalone Database" || auditSlug != "standalone-database" {
		t.Fatalf("historical Audit lost Resource identity: id=%s name=%s slug=%s", auditResourceID, auditName, auditSlug)
	}
	readded, err := store.ClassifyServiceCandidate(ctx, atomicCandidate.ID, domain.CandidateClassificationInput{Mode: "new", Name: "Standalone Database Readded", Slug: "standalone-database-readded", Kind: "postgres"})
	if err != nil || readded.ID != standalone.ID || len(readded.Businesses) != 0 {
		t.Fatalf("re-add archived Resource: %#v err=%v", readded, err)
	}

	tokenID, err := store.CreateCLIToken(ctx, "restart-integration", "restart-integration-token-hash", adminID, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatalf("create CLI token for audit reconciliation: %v", err)
	}
	createAudit := func(localPort int) string {
		t.Helper()
		id, err := store.CreateTunnelAudit(ctx, tokenID, "integration", domain.TunnelAuditInput{ServiceID: ssh.ID, Transport: "relay", LocalHost: "127.0.0.1", LocalPort: localPort, TargetHost: domain.SSHServiceHost, TargetPort: domain.SSHServicePort, ClientVersion: "integration-test"})
		if err != nil {
			t.Fatalf("create tunnel audit: %v", err)
		}
		return id
	}
	createdAudit := createAudit(31001)
	connectingAudit := createAudit(31002)
	if err := store.UpdateTunnelAudit(ctx, connectingAudit, tokenID, "CONNECTING", nil); err != nil {
		t.Fatalf("mark audit connecting: %v", err)
	}
	activeAudit := createAudit(31003)
	if err := store.UpdateTunnelAudit(ctx, activeAudit, tokenID, "CONNECTING", nil); err != nil {
		t.Fatalf("mark active audit connecting: %v", err)
	}
	if err := store.ActivateRelayTunnelAudit(ctx, activeAudit, tokenID, "restart-session"); err != nil {
		t.Fatalf("activate audit: %v", err)
	}
	reconciled, err := store.ReconcileTunnelAuditsAfterRestart(ctx)
	if err != nil {
		t.Fatalf("reconcile tunnel audits: %v", err)
	}
	if reconciled != 3 {
		t.Fatalf("reconciled audits=%d, want 3", reconciled)
	}
	for _, auditID := range []string{createdAudit, connectingAudit, activeAudit} {
		var status, result, closeReason string
		var ended bool
		if err := pool.QueryRow(ctx, `SELECT status,result,close_reason,ended_at IS NOT NULL FROM tunnel_audits WHERE id=$1`, auditID).Scan(&status, &result, &closeReason, &ended); err != nil {
			t.Fatalf("read reconciled audit %s: %v", auditID, err)
		}
		if status != "LOST" || result != "controller_restarted" || closeReason != "controller_restarted" || !ended {
			t.Fatalf("unexpected reconciled audit %s: status=%s result=%s close_reason=%s ended=%t", auditID, status, result, closeReason, ended)
		}
	}
	if reconciled, err := store.ReconcileTunnelAuditsAfterRestart(ctx); err != nil || reconciled != 0 {
		t.Fatalf("repeat audit reconciliation: count=%d err=%v", reconciled, err)
	}
}

func containsComponent(items []domain.Component, id string) bool {
	for _, item := range items {
		if item.ID == id {
			return true
		}
	}
	return false
}

func findSSHService(t *testing.T, store *Postgres, ctx context.Context, nodeID string) domain.Service {
	t.Helper()
	services, err := store.ListServices(ctx, nodeID)
	if err != nil {
		t.Fatalf("list node services: %v", err)
	}
	var found []domain.Service
	for _, service := range services {
		if service.Type == domain.ServiceTypeSSH {
			found = append(found, service)
		}
	}
	if len(found) != 1 {
		t.Fatalf("SSH services=%d, want 1; services=%#v", len(found), services)
	}
	return found[0]
}

func TestDiscoveryClassificationRejectsStaleAndKeepsNodesDistinctPostgres17(t *testing.T) {
	pool := newIntegrationDatabase(t)
	ctx := context.Background()
	if err := database.Migrate(ctx, pool, "admin", "test-hash"); err != nil {
		t.Fatal(err)
	}
	var workspaceID string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM workspaces LIMIT 1`).Scan(&workspaceID); err != nil {
		t.Fatal(err)
	}
	ctx = WithWorkspace(ctx, workspaceID)
	st := NewPostgres(pool)
	nodeA, err := st.CreateNode(ctx, domain.NodeInput{Name: "discovery-a", Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	nodeB, err := st.CreateNode(ctx, domain.NodeInput{Name: "discovery-b", Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	insertCandidate := func(nodeID, runtimeRef string, seen time.Time) string {
		t.Helper()
		var id string
		err := pool.QueryRow(ctx, `INSERT INTO service_candidates(node_id,discovery_key,suggested_name,type,runtime_type,runtime_ref,endpoint_type,endpoint_host,endpoint_port,status,last_seen_at)
			VALUES($1,'compose:shared:postgres','postgres','postgres','docker',$2,'docker','postgres',5432,'RUNNING',$3) RETURNING id::text`, nodeID, runtimeRef, seen).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	idA := insertCandidate(nodeA.ID, strings.Repeat("a", 64), time.Now().Add(-24*time.Hour))
	if _, err := st.ClassifyServiceCandidate(ctx, idA, domain.CandidateClassificationInput{Mode: "new", Name: "database-a", Slug: "database-a", Kind: "postgres"}); !errors.Is(err, ErrCandidateStale) {
		t.Fatalf("stale candidate classification error=%v, want ErrCandidateStale", err)
	}
	candidate, err := st.GetServiceCandidate(ctx, idA)
	if err != nil || candidate.State != "PENDING" {
		t.Fatalf("stale candidate changed: %#v %v", candidate, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE service_candidates SET last_seen_at=now() WHERE id=$1`, idA); err != nil {
		t.Fatal(err)
	}
	resourceA, err := st.ClassifyServiceCandidate(ctx, idA, domain.CandidateClassificationInput{Mode: "new", Name: "database-a", Slug: "database-a", Kind: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	idB := insertCandidate(nodeB.ID, strings.Repeat("b", 64), time.Now())
	resourceB, err := st.ClassifyServiceCandidate(ctx, idB, domain.CandidateClassificationInput{Mode: "new", Name: "database-b", Slug: "database-b", Kind: "postgres"})
	if err != nil {
		t.Fatal(err)
	}
	if resourceA.ID == resourceB.ID || len(resourceA.Placements) != 1 || len(resourceB.Placements) != 1 || resourceA.Placements[0].NodeID != nodeA.ID || resourceB.Placements[0].NodeID != nodeB.ID {
		t.Fatalf("same-name PostgreSQL instances merged or routed incorrectly: A=%#v B=%#v", resourceA, resourceB)
	}
	if _, err := st.ClassifyServiceCandidate(ctx, idA, domain.CandidateClassificationInput{Mode: "new", Name: "duplicate", Slug: "duplicate", Kind: "postgres"}); !errors.Is(err, ErrCandidateFinalized) {
		t.Fatalf("repeat classification error=%v, want ErrCandidateFinalized", err)
	}
	var ignoredID string
	if err := pool.QueryRow(ctx, `INSERT INTO service_candidates(node_id,discovery_key,suggested_name,type,runtime_type,runtime_ref,endpoint_type,endpoint_host,endpoint_port,status)
		VALUES($1,'container:ignored','ignored-db','postgres','docker',$2,'docker','ignored-db',5432,'RUNNING') RETURNING id::text`, nodeA.ID, strings.Repeat("c", 64)).Scan(&ignoredID); err != nil {
		t.Fatal(err)
	}
	ignored, err := st.IgnoreServiceCandidate(ctx, ignoredID)
	if err != nil || ignored.State != "IGNORED" {
		t.Fatalf("ignore candidate=%#v %v", ignored, err)
	}
	restored, err := st.RestoreServiceCandidate(ctx, ignoredID)
	if err != nil || restored.State != "PENDING" {
		t.Fatalf("restore candidate=%#v %v", restored, err)
	}
}

func newIntegrationDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	rawURL := strings.TrimSpace(os.Getenv("NODERIVO_TEST_DATABASE_URL"))
	if rawURL == "" {
		t.Skip("set NODERIVO_TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, rawURL)
	if err != nil {
		t.Fatalf("configure PostgreSQL integration connection: %v", err)
	}
	if err := admin.Ping(ctx); err != nil {
		admin.Close()
		t.Fatalf("connect to PostgreSQL integration server: %v", err)
	}
	databaseName := fmt.Sprintf("noderivo_test_%d", time.Now().UnixNano())
	identifier := pgx.Identifier{databaseName}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+identifier); err != nil {
		admin.Close()
		t.Fatalf("create PostgreSQL integration database: %v", err)
	}
	config, err := pgxpool.ParseConfig(rawURL)
	if err != nil {
		admin.Close()
		t.Fatalf("parse PostgreSQL integration URL: %v", err)
	}
	config.ConnConfig.Database = databaseName
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, `SET noderivo.system='true'`)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE "+identifier+" WITH (FORCE)")
		admin.Close()
		t.Fatalf("open PostgreSQL integration database: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		_, _ = admin.Exec(context.Background(), "DROP DATABASE "+identifier+" WITH (FORCE)")
		admin.Close()
		t.Fatalf("connect to PostgreSQL integration database: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer dropCancel()
		for {
			_, err := admin.Exec(dropCtx, "DROP DATABASE IF EXISTS "+identifier)
			if err == nil {
				break
			}
			if dropCtx.Err() != nil {
				t.Errorf("drop PostgreSQL integration database: %v", err)
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		admin.Close()
	})
	return pool
}

func dockerReport(reportID string, sampledAt time.Time, containerID, state string) protocol.Report {
	return dockerReportNamed(reportID, sampledAt, containerID, state, "integration-postgres", "db")
}

func dockerReportNamed(reportID string, sampledAt time.Time, containerID, state, name, composeService string) protocol.Report {
	return protocol.Report{
		ProtocolVersion: protocol.Version,
		ReportID:        reportID,
		AgentVersion:    "integration-test",
		SampledAt:       sampledAt,
		System:          protocol.SystemModule{ModuleState: protocol.ModuleState{ErrorCode: "UNAVAILABLE"}},
		Metrics:         protocol.MetricsModule{ModuleState: protocol.ModuleState{ErrorCode: "UNAVAILABLE"}},
		Docker: protocol.DockerModule{
			ModuleState: protocol.ModuleState{Success: true, Complete: true},
			Data: &protocol.DockerSnapshot{Containers: []protocol.Container{{
				ContainerID:     containerID,
				Name:            name,
				Image:           "postgres:17-alpine",
				State:           state,
				Status:          state,
				ComposeProject:  "integration",
				ComposeService:  composeService,
				DetailsComplete: true,
			}}},
		},
		Services: protocol.ServicesModule{ModuleState: protocol.ModuleState{ErrorCode: "UNAVAILABLE"}},
		Ingress:  protocol.IngressModule{ModuleState: protocol.ModuleState{ErrorCode: "UNAVAILABLE"}},
	}
}

func assertService(t *testing.T, service domain.Service, businessID, businessSlug, nodeID, name, slug, runtimeType, runtimeRef, endpointType, endpointHost string, endpointPort int, status string) {
	t.Helper()
	if service.BusinessID == nil || *service.BusinessID != businessID || service.BusinessSlug == nil || *service.BusinessSlug != businessSlug || service.NodeID != nodeID || service.Name != name || service.Slug != slug || service.Type != "postgres" || service.Status != status || service.RuntimeType != runtimeType || service.RuntimeRef == nil || *service.RuntimeRef != runtimeRef || service.EndpointType != endpointType || service.EndpointHost != endpointHost || service.EndpointPort != endpointPort {
		t.Fatalf("unexpected service: %#v", service)
	}
}

func TestPublicRegistrationResetAndHourlyQuota(t *testing.T) {
	pool := newIntegrationDatabase(t)
	ctx := context.Background()
	if err := database.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	st := NewPostgres(pool)
	const email = "tester@example.invalid"
	issue := func(purpose, token string) {
		t.Helper()
		if err := st.IssueAccountLink(ctx, purpose, email, token, "ip", "email"); err != nil {
			t.Fatal(err)
		}
	}
	issue("reset", "before")
	if valid, err := st.AccountLinkValid(ctx, "reset", "before"); valid || err != nil {
		t.Fatalf("unbound reset %t %v", valid, err)
	}
	issue("signup", "first")
	id, err := st.CompleteAccountLink(ctx, "signup", "first", "tester", "old-hash")
	if err != nil {
		t.Fatal(err)
	}
	u, _, err := st.AuthenticateUser(ctx, "tester")
	if err != nil || u.ID != id || u.Role != "user" || u.WorkspaceRole != "owner" || u.WorkspaceID == "" {
		t.Fatalf("signup identity %+v %v", u, err)
	}
	if _, err := st.CompleteAccountLink(ctx, "signup", "first", "tester", "old-hash"); !errors.Is(err, ErrNotFound) {
		t.Fatal("replayed signup", err)
	}
	issue("reset", "second")
	issue("reset", "third")
	if err := st.IssueAccountLink(ctx, "reset", email, "fourth", "ip", "email"); !errors.Is(err, ErrMailLimit) {
		t.Fatal("mail limit", err)
	}
	if _, err := st.CreateCLIToken(ctx, "test", "token", id, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CompleteAccountLink(ctx, "reset", "second", "", "new-hash"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AuthenticateCLIToken(ctx, "token"); !errors.Is(err, ErrNotFound) {
		t.Fatal("CLI token survived", err)
	}
	if _, err := st.CompleteAccountLink(ctx, "reset", "third", "", "other"); !errors.Is(err, ErrNotFound) {
		t.Fatal("sibling reset survived", err)
	}
	if _, hash, err := st.AuthenticateUser(ctx, "tester"); err != nil || hash != "new-hash" {
		t.Fatal("reset", err)
	}
	for i := 0; i < 3; i++ {
		ok, err := NewPostgres(pool).AdmitOfficialHour(ctx, u.WorkspaceID, 2)
		if err != nil || ok != (i < 2) {
			t.Fatal("hourly", i, ok, err)
		}
	}
	// Move the stored counter back one window, then race admissions through separate clients.
	if _, err := st.pool.Exec(WithWorkspace(ctx, u.WorkspaceID), `UPDATE official_gateway_hours SET window_start=window_start-interval '1 hour' WHERE workspace_id=$1`, u.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	type admission struct {
		allowed bool
		err     error
	}
	results := make(chan admission, 8)
	for i := 0; i < cap(results); i++ {
		go func() {
			ok, err := NewPostgres(pool).AdmitOfficialHour(ctx, u.WorkspaceID, 2)
			results <- admission{ok, err}
		}()
	}
	accepted := 0
	for i := 0; i < cap(results); i++ {
		r := <-results
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.allowed {
			accepted++
		}
	}
	if accepted != 2 {
		t.Fatalf("admitted %d concurrent starts after rollover", accepted)
	}

}

func TestPlatformMailRevisionAndAudit(t *testing.T) {
	pool := newIntegrationDatabase(t)
	ctx := context.Background()
	if err := database.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	st := NewPostgres(pool)
	s, err := st.PlatformMail(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const actor = "00000000-0000-4000-8000-000000000001"
	s.Draft = &MailRoute{Host: "smtp.example.test", Port: 587, Secret: "sealed"}
	if err := st.SavePlatformMail(ctx, s, actor, "draft"); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePlatformMail(ctx, s, actor, "activate"); !errors.Is(err, ErrMailConflict) {
		t.Fatal("stale update", err)
	}
	current, err := NewPostgres(pool).PlatformMail(ctx)
	if err != nil || current.Revision != 1 || current.Active != nil || current.Draft.Secret != "sealed" {
		t.Fatal("draft persistence", err)
	}
	var count int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM platform_mail_audit WHERE actor_id=$1 AND action='draft'", actor).Scan(&count); err != nil || count != 1 {
		t.Fatal("audit", count, err)
	}
}
