package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
)

func TestUpdaterInstallsVerifiedSameOriginAgent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test candidate uses a shell script")
	}
	stateDir := t.TempDir()
	binDir := t.TempDir()
	binaryPath := filepath.Join(binDir, "noderivo-agent")
	updaterPath := filepath.Join(binDir, "noderivo-agent-updater")
	if err := os.WriteFile(binaryPath, []byte("#!/bin/sh\necho 'noderivo-agent old'\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(updaterPath, []byte("#!/bin/sh\necho 'noderivo-agent-updater old'\n"), 0755); err != nil {
		t.Fatal(err)
	}
	target := "1.2.3+build"
	candidate := []byte("#!/bin/sh\necho 'noderivo-agent " + target + "'\n")
	digest := sha256.Sum256(candidate)
	updaterCandidate := []byte("#!/bin/sh\necho 'noderivo-agent-updater " + target + "'\n")
	updaterDigest := sha256.Sum256(updaterCandidate)
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/downloads/agent-release.json":
			_ = json.NewEncoder(w).Encode(protocol.AgentReleaseManifest{Version: target, Architecture: runtime.GOARCH, Agent: protocol.AgentReleaseArtifact{URL: server.URL + "/downloads/noderivo-agent-linux-amd64", SHA256: hex.EncodeToString(digest[:])}, Updater: protocol.AgentReleaseArtifact{URL: server.URL + "/downloads/noderivo-agent-updater-linux-amd64", SHA256: hex.EncodeToString(updaterDigest[:])}})
		case "/downloads/noderivo-agent-linux-amd64":
			_, _ = w.Write(candidate)
		case "/downloads/noderivo-agent-updater-linux-amd64":
			_, _ = w.Write(updaterCandidate)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	if err := writeJSONAtomic(filepath.Join(stateDir, RequestFile), protocol.AgentUpgradeRequest{TargetVersion: target, RequestedAt: time.Now()}, 0640); err != nil {
		t.Fatal(err)
	}
	restarted := false
	updater := Updater{ServerURL: server.URL, StateDir: stateDir, BinaryPath: binaryPath, UpdaterPath: updaterPath, Restart: func(context.Context) error { restarted = true; return nil }, VerifyReady: func(context.Context, string) error { return nil }}
	if err := updater.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !restarted {
		t.Fatal("Agent was not restarted")
	}
	data, err := os.ReadFile(binaryPath)
	if err != nil || string(data) != string(candidate) {
		t.Fatalf("installed binary = %q, err=%v", data, err)
	}
	state, present, err := (Requester{StateDir: stateDir, CurrentVersion: target}).PendingStatus()
	if err != nil || !present || state.Status != "SUCCEEDED" {
		t.Fatalf("status = %+v, present=%v, err=%v", state, present, err)
	}
}

func TestUpdaterRejectsCrossOriginArtifact(t *testing.T) {
	stateDir := t.TempDir()
	binaryPath := filepath.Join(t.TempDir(), "noderivo-agent")
	updaterPath := filepath.Join(filepath.Dir(binaryPath), "noderivo-agent-updater")
	_ = os.WriteFile(binaryPath, []byte("old"), 0755)
	_ = os.WriteFile(updaterPath, []byte("old"), 0755)
	target := "1.2.3"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(protocol.AgentReleaseManifest{Version: target, Architecture: runtime.GOARCH, Agent: protocol.AgentReleaseArtifact{URL: "https://evil.example/agent", SHA256: strings.Repeat("0", 64)}, Updater: protocol.AgentReleaseArtifact{URL: "/downloads/noderivo-agent-updater-linux-amd64", SHA256: strings.Repeat("0", 64)}})
	}))
	defer server.Close()
	if err := writeJSONAtomic(filepath.Join(stateDir, RequestFile), protocol.AgentUpgradeRequest{TargetVersion: target, RequestedAt: time.Now()}, 0640); err != nil {
		t.Fatal(err)
	}
	if err := (Updater{ServerURL: server.URL, StateDir: stateDir, BinaryPath: binaryPath, UpdaterPath: updaterPath}).Run(context.Background()); err == nil {
		t.Fatal("expected cross-origin artifact rejection")
	}
}

func TestUpdaterRollsBackAgentAndUpdaterWhenHealthCheckFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test candidate uses a shell script")
	}
	stateDir := t.TempDir()
	binDir := t.TempDir()
	binaryPath := filepath.Join(binDir, "noderivo-agent")
	updaterPath := filepath.Join(binDir, "noderivo-agent-updater")
	oldAgent := []byte("#!/bin/sh\necho 'noderivo-agent old'\n")
	oldUpdater := []byte("#!/bin/sh\necho 'noderivo-agent-updater old'\n")
	if err := os.WriteFile(binaryPath, oldAgent, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(updaterPath, oldUpdater, 0755); err != nil {
		t.Fatal(err)
	}
	target := "1.2.4+rollback"
	newAgent := []byte("#!/bin/sh\necho 'noderivo-agent " + target + "'\n")
	newUpdater := []byte("#!/bin/sh\necho 'noderivo-agent-updater " + target + "'\n")
	agentDigest := sha256.Sum256(newAgent)
	updaterDigest := sha256.Sum256(newUpdater)
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/downloads/agent-release.json":
			_ = json.NewEncoder(w).Encode(protocol.AgentReleaseManifest{
				Version: target, Architecture: runtime.GOARCH,
				Agent:   protocol.AgentReleaseArtifact{URL: "/downloads/noderivo-agent-linux-amd64", SHA256: hex.EncodeToString(agentDigest[:])},
				Updater: protocol.AgentReleaseArtifact{URL: "/downloads/noderivo-agent-updater-linux-amd64", SHA256: hex.EncodeToString(updaterDigest[:])},
			})
		case "/downloads/noderivo-agent-linux-amd64":
			_, _ = w.Write(newAgent)
		case "/downloads/noderivo-agent-updater-linux-amd64":
			_, _ = w.Write(newUpdater)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	if err := writeJSONAtomic(filepath.Join(stateDir, RequestFile), protocol.AgentUpgradeRequest{TargetVersion: target, RequestedAt: time.Now()}, 0640); err != nil {
		t.Fatal(err)
	}
	restarts := 0
	err := (Updater{
		ServerURL: server.URL, StateDir: stateDir, BinaryPath: binaryPath, UpdaterPath: updaterPath,
		Restart:     func(context.Context) error { restarts++; return nil },
		VerifyReady: func(context.Context, string) error { return errors.New("not ready") },
	}).Run(context.Background())
	if err == nil {
		t.Fatal("expected health check failure")
	}
	if restarts != 2 {
		t.Fatalf("restart count = %d, want 2", restarts)
	}
	if data, readErr := os.ReadFile(binaryPath); readErr != nil || string(data) != string(oldAgent) {
		t.Fatalf("rolled back Agent = %q, err=%v", data, readErr)
	}
	if data, readErr := os.ReadFile(updaterPath); readErr != nil || string(data) != string(oldUpdater) {
		t.Fatalf("rolled back updater = %q, err=%v", data, readErr)
	}
	state, present, readErr := (Requester{StateDir: stateDir, CurrentVersion: "old"}).PendingStatus()
	if readErr != nil || !present || state.Status != "FAILED" || state.ErrorCode != "health_check_failed" {
		t.Fatalf("status = %+v, present=%v, err=%v", state, present, readErr)
	}
}
