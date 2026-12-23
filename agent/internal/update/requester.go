package update

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
)

const (
	RequestFile = "upgrade-request.json"
	StatusFile  = "upgrade-status.json"
	ReadyFile   = "agent-ready.json"
)

type Requester struct {
	StateDir       string
	CurrentVersion string
}

func (r Requester) MarkReady() error {
	return writeJSONAtomic(filepath.Join(r.StateDir, ReadyFile), protocol.AgentUpgradeState{TargetVersion: r.CurrentVersion, Status: "READY", UpdatedAt: time.Now().UTC()}, 0644)
}

func (r Requester) Request(targetVersion string) error {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return errors.New("managed upgrades require Linux amd64; rerun the installer")
	}
	targetVersion = strings.TrimSpace(targetVersion)
	if targetVersion == "" || len(targetVersion) > 100 || strings.ContainsAny(targetVersion, "\r\n/\\") {
		return errors.New("invalid target version")
	}
	if targetVersion == r.CurrentVersion {
		return errors.New("agent is already running the target version")
	}
	request := protocol.AgentUpgradeRequest{TargetVersion: targetVersion, RequestedAt: time.Now().UTC()}
	return writeJSONAtomic(filepath.Join(r.StateDir, RequestFile), request, 0640)
}

func (r Requester) PendingStatus() (protocol.AgentUpgradeState, bool, error) {
	path := filepath.Join(r.StateDir, StatusFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return protocol.AgentUpgradeState{}, false, nil
	}
	if err != nil {
		return protocol.AgentUpgradeState{}, false, err
	}
	var state protocol.AgentUpgradeState
	if err := json.Unmarshal(data, &state); err != nil {
		return protocol.AgentUpgradeState{}, false, err
	}
	if state.Status == "INSTALLED" {
		if state.TargetVersion == r.CurrentVersion {
			state.Status = "SUCCEEDED"
		} else {
			// The root updater writes INSTALLED immediately before restarting the
			// service. The old process must stay silent during that small window;
			// the newly started version will confirm success.
			return protocol.AgentUpgradeState{}, false, nil
		}
	}
	return state, true, nil
}

func (r Requester) ClearStatus() error {
	err := os.Remove(filepath.Join(r.StateDir, StatusFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func writeJSONAtomic(path string, value any, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
		return err
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".noderivo-update-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(mode); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(append(data, '\n')); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryPath, path)
}
