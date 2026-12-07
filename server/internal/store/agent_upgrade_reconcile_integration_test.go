package store

import (
	"context"
	"testing"
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
	"github.com/miaonex/noderivo/server/internal/database"
	"github.com/miaonex/noderivo/server/internal/domain"
)

func TestManualNewerAgentClearsStaleFailureButKeepsAudit(t *testing.T) {
	pool := newIntegrationDatabase(t)
	ctx := context.Background()
	if err := database.Migrate(ctx, pool, "admin", "test-hash"); err != nil {
		t.Fatal(err)
	}
	var workspaceID string
	if err := pool.QueryRow(ctx, `SELECT w.id::text FROM workspaces w JOIN users u ON u.id=w.owner_user_id WHERE u.role='admin'`).Scan(&workspaceID); err != nil {
		t.Fatal(err)
	}
	ctx = WithWorkspace(ctx, workspaceID)
	st := NewPostgres(pool)
	node, err := st.CreateNode(ctx, domain.NodeInput{Name: "manual-upgrade-node", Criticality: "NORMAL", ProtectionMode: "AUTO", ManualRoles: []string{}, RoleOverrides: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	failed := func(target string) {
		t.Helper()
		if err := st.RequestAgentUpgrade(ctx, node.ID, target); err != nil {
			t.Fatal(err)
		}
		if err := st.UpdateAgentUpgrade(ctx, node.ID, target, "FAILED", "manifest_mismatch"); err != nil {
			t.Fatal(err)
		}
	}
	assertCleared := func(target string) {
		t.Helper()
		var version string
		var desired, status, code *string
		if err := pool.QueryRow(ctx, `SELECT agent_version,desired_agent_version,agent_upgrade_status,agent_upgrade_error FROM nodes WHERE id=$1`, node.ID).Scan(&version, &desired, &status, &code); err != nil {
			t.Fatal(err)
		}
		if version != "0.2.31" || desired != nil || status != nil || code != nil {
			t.Fatalf("current Agent state = %s %v %v %v", version, desired, status, code)
		}
		var auditStatus, auditCode string
		if err := pool.QueryRow(ctx, `SELECT status,error_code FROM agent_upgrade_audits WHERE node_id=$1 AND target_version=$2 ORDER BY requested_at DESC LIMIT 1`, node.ID, target).Scan(&auditStatus, &auditCode); err != nil {
			t.Fatal(err)
		}
		if auditStatus != "FAILED" || auditCode != "manifest_mismatch" {
			t.Fatalf("historical audit = %s %s", auditStatus, auditCode)
		}
	}
	failed("0.2.29")
	if err := st.TouchNode(ctx, node.ID, "0.2.28"); err != nil {
		t.Fatal(err)
	}
	var statusBefore string
	if err := pool.QueryRow(ctx, `SELECT agent_upgrade_status FROM nodes WHERE id=$1`, node.ID).Scan(&statusBefore); err != nil {
		t.Fatal(err)
	}
	if statusBefore != "FAILED" {
		t.Fatalf("older Agent unexpectedly cleared failed upgrade: %s", statusBefore)
	}
	if err := st.TouchNode(ctx, node.ID, "0.2.31"); err != nil {
		t.Fatal(err)
	}
	assertCleared("0.2.29")
	failed("0.2.30")
	if _, err := st.ApplyReport(ctx, node.ID, protocol.Report{AgentVersion: "0.2.31", ReportID: "newer-manual-agent", SampledAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	assertCleared("0.2.30")
}

func TestNewerAgentVersion(t *testing.T) {
	for _, tc := range []struct {
		actual, target string
		want           bool
	}{
		{"0.2.31", "0.2.29", true},
		{"v0.2.31", "0.2.29", true},
		{"0.3.0", "0.2.99", true},
		{"0.2.29", "0.2.29", false},
		{"0.2.28", "0.2.29", false},
		{"0.2.31-dev", "0.2.29", false},
		{"unknown", "0.2.29", false},
	} {
		if got := newerAgentVersion(tc.actual, tc.target); got != tc.want {
			t.Errorf("newerAgentVersion(%q, %q) = %t, want %t", tc.actual, tc.target, got, tc.want)
		}
	}
}
