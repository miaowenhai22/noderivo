package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
	"github.com/miaonex/noderivo/server/internal/database"
	"github.com/miaonex/noderivo/server/internal/domain"
)

func TestSwarmTaskReplacementPreservesResourceAndHTTPProfilePostgres17(t *testing.T) {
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
	node, err := st.CreateNode(ctx, domain.NodeInput{Name: "swarm-identity-node", Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	firstID, secondID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	serviceID := strings.Repeat("s", 25)
	container := func(id, taskID, swarmID, slot string) protocol.Container {
		return protocol.Container{ContainerID: id, Name: "sample_nacos." + slot + "." + taskID, Image: "nacos:latest", State: "running",
			SwarmServiceID: swarmID, SwarmServiceName: "sample_nacos", SwarmTaskID: taskID, SwarmTaskName: "sample_nacos." + slot + "." + taskID,
			TCPEndpoints: []protocol.TCPEndpoint{{Port: 8848, Source: "listening", Address: "0.0.0.0", WebProtocol: "http/1.1"}}, EndpointScan: "complete"}
	}
	base := time.Now().UTC().Truncate(time.Microsecond)
	report := func(id string, step int, containers ...protocol.Container) {
		t.Helper()
		_, err := st.ApplyReport(ctx, node.ID, protocol.Report{ProtocolVersion: protocol.Version, ReportID: id, AgentVersion: "test", SampledAt: base.Add(time.Duration(step) * time.Second), Docker: protocol.DockerModule{ModuleState: protocol.ModuleState{Success: true, Complete: true}, Data: &protocol.DockerSnapshot{Containers: containers}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	// A prior Agent knew only the Docker container ID. The first upgraded
	// report must migrate that exact existing record, not create a new one.
	legacy := container(firstID, strings.Repeat("t", 25), "", "1")
	legacy.SwarmServiceName, legacy.SwarmTaskID, legacy.SwarmTaskName = "", "", ""
	report("legacy", 1, legacy)
	var resourceID string
	if err := pool.QueryRow(ctx, `SELECT component_id::text FROM component_placements WHERE node_id=$1 AND discovery_key=$2`, node.ID, "tcp:v1:container:"+firstID+":8848").Scan(&resourceID); err != nil {
		t.Fatal(err)
	}
	profile, err := st.ConfirmHTTPProfile(ctx, resourceID, resourceID, ownerID)
	if err != nil || !profile.Enabled {
		t.Fatalf("confirm profile: %+v %v", profile, err)
	}
	first := container(firstID, strings.Repeat("t", 25), serviceID, "1")
	report("upgraded-agent", 2, first)
	newKey := "tcp:v2:swarm:" + serviceID + ":slot:1:8848"
	var reboundID string
	if err := pool.QueryRow(ctx, `SELECT component_id::text FROM component_placements WHERE node_id=$1 AND discovery_key=$2`, node.ID, newKey).Scan(&reboundID); err != nil || reboundID != resourceID {
		t.Fatalf("upgrade lost Resource ID: %s %v", reboundID, err)
	}
	second := container(secondID, strings.Repeat("u", 25), serviceID, "1")
	report("new-task", 3, second)
	resource, err := st.GetResource(ctx, resourceID)
	if err != nil || resource.Placements[0].RuntimeRef == nil || *resource.Placements[0].RuntimeRef != secondID || resource.WebProtocol == nil || *resource.WebProtocol != "http/1.1" {
		t.Fatalf("replacement changed Resource: %+v %v", resource, err)
	}
	if _, _, err := st.GetApprovedHTTPProfile(ctx, resourceID); err != nil {
		t.Fatalf("replacement lost approved HTTP Profile: %v", err)
	}
	// Another deployment using the same name, port and slot has a distinct
	// Swarm Service ID and never inherits the first deployment's Profile.
	other := container(strings.Repeat("c", 64), strings.Repeat("v", 25), strings.Repeat("x", 25), "1")
	report("second-deployment", 4, second, other)
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM component_placements WHERE node_id=$1 AND endpoint_port=8848 AND status='RUNNING'`, node.ID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("distinct deployments merged: %d %v", count, err)
	}
}

func TestSwarmTaskMoveToAnotherNodeDoesNotInheritResourceProfilePostgres17(t *testing.T) {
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
	firstNode, err := st.CreateNode(ctx, domain.NodeInput{Name: "move-source", Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	secondNode, err := st.CreateNode(ctx, domain.NodeInput{Name: "move-target", Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	container := func(id, task string) protocol.Container {
		return protocol.Container{ContainerID: id, Name: "demo.1." + task, State: "running", SwarmServiceID: strings.Repeat("s", 25), SwarmServiceName: "demo", SwarmTaskID: task, SwarmTaskName: "demo.1." + task,
			TCPEndpoints: []protocol.TCPEndpoint{{Port: 8848, Source: "listening", Address: "0.0.0.0", WebProtocol: "http/1.1"}}, EndpointScan: "complete"}
	}
	report := func(nodeID, reportID string, step int, containers ...protocol.Container) {
		t.Helper()
		_, err := st.ApplyReport(ctx, nodeID, protocol.Report{ProtocolVersion: protocol.Version, ReportID: reportID, AgentVersion: "test", SampledAt: time.Now().Add(time.Duration(step) * time.Second), Docker: protocol.DockerModule{ModuleState: protocol.ModuleState{Success: true, Complete: true}, Data: &protocol.DockerSnapshot{Containers: containers}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	key := "tcp:v2:swarm:" + strings.Repeat("s", 25) + ":slot:1:8848"
	report(firstNode.ID, "before-move", 1, container(strings.Repeat("a", 64), strings.Repeat("t", 25)))
	var oldResource string
	if err := pool.QueryRow(ctx, `SELECT component_id::text FROM component_placements WHERE node_id=$1 AND discovery_key=$2`, firstNode.ID, key).Scan(&oldResource); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ConfirmHTTPProfile(ctx, oldResource, oldResource, ownerID); err != nil {
		t.Fatal(err)
	}
	report(firstNode.ID, "source-empty", 2)
	report(secondNode.ID, "after-move", 3, container(strings.Repeat("b", 64), strings.Repeat("u", 25)))
	var newResource string
	if err := pool.QueryRow(ctx, `SELECT component_id::text FROM component_placements WHERE node_id=$1 AND discovery_key=$2`, secondNode.ID, key).Scan(&newResource); err != nil {
		t.Fatal(err)
	}
	if newResource == oldResource {
		t.Fatal("cross-Node move inherited an approved Resource identity")
	}
	if _, _, err := st.GetApprovedHTTPProfile(ctx, newResource); err == nil {
		t.Fatal("cross-Node Resource inherited the previous HTTP Profile")
	}
}
