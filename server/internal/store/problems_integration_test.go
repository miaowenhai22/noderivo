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

func TestProblemAccuracyLifecycle(t *testing.T) {
	pool := newIntegrationDatabase(t)
	ctx := context.Background()
	if err := database.Migrate(ctx, pool, "admin", "test-hash"); err != nil {
		t.Fatal(err)
	}
	var workspaceID, userID string
	if err := pool.QueryRow(ctx, `SELECT w.id::text,u.id::text FROM workspaces w JOIN users u ON u.id=w.owner_user_id WHERE u.role='admin'`).Scan(&workspaceID, &userID); err != nil {
		t.Fatal(err)
	}
	ctx = WithWorkspace(ctx, workspaceID)
	st := NewPostgres(pool)
	node, err := st.CreateNode(ctx, domain.NodeInput{Name: "accuracy-node", Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	serviceID := strings.Repeat("s", 25)
	old := protocol.Container{ContainerID: strings.Repeat("a", 64), Name: "app.1.old-task", State: "exited", HealthStatus: "unhealthy", ExitCode: intPtr(143), DetailsComplete: true, SwarmServiceID: serviceID, SwarmTaskID: "old-task"}
	current := protocol.Container{ContainerID: strings.Repeat("b", 64), Name: "app.1.current-task", State: "running", HealthStatus: "healthy", DetailsComplete: true, SwarmServiceID: serviceID, SwarmTaskID: "current-task"}
	ordinary := protocol.Container{ContainerID: strings.Repeat("c", 64), Name: "batch-job", State: "exited", ExitCode: intPtr(1), DetailsComplete: true}
	services := []protocol.SwarmService{{ID: serviceID, Name: "app", Desired: 1, Running: 1}}
	step := 0
	report := func(containers []protocol.Container, swarm []protocol.SwarmService) {
		t.Helper()
		step++
		input := protocol.Report{ProtocolVersion: protocol.Version, ReportID: "problem-accuracy-" + time.Now().Format("150405") + string(rune('a'+step)), AgentVersion: "test", SampledAt: time.Now().Add(time.Duration(step) * time.Second), Docker: protocol.DockerModule{ModuleState: protocol.ModuleState{Success: true, Complete: true}, Data: &protocol.DockerSnapshot{Containers: containers, SwarmComplete: true, SwarmServices: swarm}}}
		if _, err := st.ApplyReport(ctx, node.ID, input); err != nil {
			t.Fatal(err)
		}
		if err := st.ReconcileProblems(ctx, 2*time.Minute, 15*time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	check := func(wantType string, want int) []domain.Problem {
		t.Helper()
		items, err := st.ListProblems(ctx, 200, 0, 2*time.Minute, 15*time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, item := range items {
			if item.Type == wantType {
				count++
			}
		}
		if count != want {
			t.Fatalf("%s current=%d want=%d, all=%+v", wantType, count, want, items)
		}
		return items
	}
	report([]protocol.Container{old, current, ordinary}, services)
	check("CONTAINER_ABNORMAL", 0)
	check("CONTAINER_UNHEALTHY", 0)
	check("CONTAINER_NOT_RUNNING", 0)
	current.HealthStatus = "unhealthy"
	report([]protocol.Container{old, current, ordinary}, services)
	items := check("CONTAINER_UNHEALTHY", 1)
	report([]protocol.Container{old, current, ordinary}, services)
	check("CONTAINER_UNHEALTHY", 1)
	if ok, err := st.SetProblemAcknowledged(ctx, items[0].ID, userID, true); err != nil || !ok {
		t.Fatalf("ack: %v %v", ok, err)
	}
	items = check("CONTAINER_UNHEALTHY", 1)
	if items[0].AcknowledgedAt == nil {
		t.Fatal("acknowledgement hidden or lost")
	}
	current.HealthStatus = "healthy"
	report([]protocol.Container{old, current, ordinary}, services)
	check("CONTAINER_UNHEALTHY", 0)
	services[0].Running = 0
	report([]protocol.Container{old, ordinary}, services)
	check("SWARM_REPLICAS", 1)
	report([]protocol.Container{old, ordinary}, services)
	check("SWARM_REPLICAS", 1)
	services[0].Running = 1
	report([]protocol.Container{old, current, ordinary}, services)
	check("SWARM_REPLICAS", 0)
	ordinary.RestartPolicy = "always"
	report([]protocol.Container{old, current, ordinary}, services)
	check("CONTAINER_ABNORMAL", 0)
	ordinary.RestartPolicy = "on-failure"
	report([]protocol.Container{old, current, ordinary}, services)
	check("CONTAINER_ABNORMAL", 1)
	report([]protocol.Container{old, current}, services)
	check("CONTAINER_ABNORMAL", 0)
	if _, err := pool.Exec(ctx, `INSERT INTO node_metrics(node_id,memory_total,memory_available,memory_used,memory_usage_percent,disks,sampled_at,received_at) VALUES($1,100,50,50,50,'[{"mount_point":"/data","usage_percent":91}]',now(),now())`, node.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE nodes SET metrics_last_success_at=now() WHERE id=$1`, node.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.ReconcileProblems(ctx, 2*time.Minute, 15*time.Minute); err != nil {
		t.Fatal(err)
	}
	check("DISK_HIGH", 1)
}

func intPtr(v int) *int { return &v }
