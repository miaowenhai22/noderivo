package update

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
)

func TestRequesterWritesRequestAndReportsInstalledVersion(t *testing.T) {
	directory := t.TempDir()
	requester := Requester{StateDir: directory, CurrentVersion: "1.2.3+new"}
	if err := requester.Request("1.2.4+next"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(directory, RequestFile)); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(filepath.Join(directory, StatusFile), protocol.AgentUpgradeState{TargetVersion: "1.2.3+new", Status: "INSTALLED", UpdatedAt: time.Now()}, 0644); err != nil {
		t.Fatal(err)
	}
	state, present, err := requester.PendingStatus()
	if err != nil || !present || state.Status != "SUCCEEDED" {
		t.Fatalf("status = %+v, present=%v, err=%v", state, present, err)
	}
}

func TestRequesterRejectsCurrentVersion(t *testing.T) {
	err := (Requester{StateDir: t.TempDir(), CurrentVersion: "1.2.3"}).Request("1.2.3")
	if err == nil {
		t.Fatal("expected current version to be rejected")
	}
}
