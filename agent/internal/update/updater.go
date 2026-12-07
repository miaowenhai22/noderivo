package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
)

type Updater struct {
	ServerURL   string
	StateDir    string
	BinaryPath  string
	UpdaterPath string
	Client      *http.Client
	Restart     func(context.Context) error
	VerifyReady func(context.Context, string) error
}

func (u Updater) Run(ctx context.Context) error {
	requestPath := filepath.Join(u.StateDir, RequestFile)
	request, err := readRequest(requestPath)
	if err != nil {
		return err
	}
	_ = os.Remove(requestPath)
	fail := func(code string, cause error) error {
		_ = u.writeState(request.TargetVersion, "FAILED", code)
		return cause
	}

	base, err := validatedServerURL(u.ServerURL)
	if err != nil {
		return fail("invalid_server_url", err)
	}
	manifestURL := base.ResolveReference(&url.URL{Path: "/downloads/agent-release.json"})
	var manifest protocol.AgentReleaseManifest
	if err := u.getJSON(ctx, manifestURL.String(), &manifest); err != nil {
		return fail("manifest_download_failed", err)
	}
	if manifest.Version != request.TargetVersion || manifest.Architecture != runtime.GOARCH || !validSHA256(manifest.Agent.SHA256) || !validSHA256(manifest.Updater.SHA256) {
		return fail("manifest_mismatch", errors.New("release manifest does not match the requested version and architecture"))
	}
	artifactURL, err := validatedArtifactURL(base, manifest.Agent.URL)
	if err != nil {
		return fail("invalid_artifact_url", err)
	}
	updaterURL, err := validatedUpdaterURL(base, manifest.Updater.URL)
	if err != nil {
		return fail("invalid_updater_url", err)
	}
	if err := u.writeState(request.TargetVersion, "DOWNLOADING", ""); err != nil {
		return err
	}
	binaryPath := u.BinaryPath
	if binaryPath == "" {
		binaryPath = "/usr/local/bin/noderivo-agent"
	}
	candidate, err := downloadCandidate(ctx, u.httpClient(), artifactURL, filepath.Dir(binaryPath), manifest.Agent.SHA256)
	if err != nil {
		return fail("artifact_download_failed", err)
	}
	defer os.Remove(candidate)
	if err := verifyCandidate(ctx, candidate, "noderivo-agent", request.TargetVersion); err != nil {
		return fail("candidate_invalid", err)
	}
	updaterPath := u.UpdaterPath
	if updaterPath == "" {
		updaterPath = "/usr/local/libexec/noderivo-agent-updater"
	}
	updaterCandidate, err := downloadCandidate(ctx, u.httpClient(), updaterURL, filepath.Dir(updaterPath), manifest.Updater.SHA256)
	if err != nil {
		return fail("updater_download_failed", err)
	}
	defer os.Remove(updaterCandidate)
	if err := verifyCandidate(ctx, updaterCandidate, "noderivo-agent-updater", request.TargetVersion); err != nil {
		return fail("updater_candidate_invalid", err)
	}
	if err := u.writeState(request.TargetVersion, "INSTALLING", ""); err != nil {
		return err
	}
	backup := binaryPath + ".previous"
	_ = os.Remove(backup)
	if err := os.Rename(binaryPath, backup); err != nil {
		return fail("backup_failed", fmt.Errorf("back up current Agent: %w", err))
	}
	if err := os.Rename(candidate, binaryPath); err != nil {
		_ = os.Rename(backup, binaryPath)
		return fail("install_failed", fmt.Errorf("install Agent: %w", err))
	}
	if err := os.Chmod(binaryPath, 0755); err != nil {
		_ = rollback(binaryPath, backup)
		return fail("install_failed", err)
	}
	updaterBackup := updaterPath + ".previous"
	_ = os.Remove(updaterBackup)
	if err := os.Rename(updaterPath, updaterBackup); err != nil {
		_ = rollback(binaryPath, backup)
		return fail("updater_backup_failed", err)
	}
	if err := os.Rename(updaterCandidate, updaterPath); err != nil {
		_ = os.Rename(updaterBackup, updaterPath)
		_ = rollback(binaryPath, backup)
		return fail("updater_install_failed", err)
	}
	if err := os.Chmod(updaterPath, 0755); err != nil {
		_ = rollback(updaterPath, updaterBackup)
		_ = rollback(binaryPath, backup)
		return fail("updater_install_failed", err)
	}
	_ = os.Remove(filepath.Join(u.StateDir, ReadyFile))
	restart := u.Restart
	if restart == nil {
		restart = restartAgent
	}
	if err := restart(ctx); err != nil {
		_ = rollback(updaterPath, updaterBackup)
		_ = rollback(binaryPath, backup)
		_ = u.writeState(request.TargetVersion, "FAILED", "restart_failed")
		_ = restart(ctx)
		return fmt.Errorf("restart upgraded Agent: %w", err)
	}
	verifyReady := u.VerifyReady
	if verifyReady == nil {
		verifyReady = u.waitReady
	}
	if err := verifyReady(ctx, request.TargetVersion); err != nil {
		_ = rollback(updaterPath, updaterBackup)
		_ = rollback(binaryPath, backup)
		_ = u.writeState(request.TargetVersion, "FAILED", "health_check_failed")
		_ = restart(ctx)
		return fmt.Errorf("verify upgraded Agent: %w", err)
	}
	if err := u.writeState(request.TargetVersion, "INSTALLED", ""); err != nil {
		return err
	}
	return nil
}

func (u Updater) waitReady(ctx context.Context, targetVersion string) error {
	deadline := time.NewTimer(20 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		data, err := os.ReadFile(filepath.Join(u.StateDir, ReadyFile))
		if err == nil {
			var ready protocol.AgentUpgradeState
			if json.Unmarshal(data, &ready) == nil && ready.Status == "READY" && ready.TargetVersion == targetVersion {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.New("upgraded Agent did not become ready")
		case <-ticker.C:
		}
	}
}

func (u Updater) writeState(target, status, code string) error {
	return writeJSONAtomic(filepath.Join(u.StateDir, StatusFile), protocol.AgentUpgradeState{TargetVersion: target, Status: status, ErrorCode: code, UpdatedAt: time.Now().UTC()}, 0644)
}

func (u Updater) httpClient() *http.Client {
	if u.Client != nil {
		return u.Client
	}
	return &http.Client{Timeout: 2 * time.Minute}
}

func (u Updater) getJSON(ctx context.Context, address string, dst any) error {
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	response, err := u.httpClient().Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("Controller returned status %d", response.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(dst)
}

func readRequest(path string) (protocol.AgentUpgradeRequest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return protocol.AgentUpgradeRequest{}, err
	}
	var request protocol.AgentUpgradeRequest
	if err := json.Unmarshal(data, &request); err != nil {
		return protocol.AgentUpgradeRequest{}, err
	}
	if strings.TrimSpace(request.TargetVersion) == "" || request.RequestedAt.IsZero() {
		return protocol.AgentUpgradeRequest{}, errors.New("invalid upgrade request")
	}
	return request, nil
}

func validatedServerURL(value string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimRight(strings.TrimSpace(value), "/"))
	if err != nil || parsed.Host == "" {
		return nil, errors.New("invalid Controller URL")
	}
	if parsed.Scheme != "https" && !(parsed.Scheme == "http" && (parsed.Hostname() == "localhost" || parsed.Hostname() == "127.0.0.1" || parsed.Hostname() == "::1")) {
		return nil, errors.New("Controller URL must use HTTPS")
	}
	return parsed, nil
}

func validatedArtifactURL(base *url.URL, reference string) (string, error) {
	return validatedFixedURL(base, reference, "/downloads/noderivo-agent-linux-amd64")
}

func validatedUpdaterURL(base *url.URL, reference string) (string, error) {
	return validatedFixedURL(base, reference, "/downloads/noderivo-agent-updater-linux-amd64")
}

func validatedFixedURL(base *url.URL, reference, expectedPath string) (string, error) {
	parsed, err := url.Parse(reference)
	if err != nil {
		return "", err
	}
	resolved := base.ResolveReference(parsed)
	if !strings.EqualFold(resolved.Scheme, base.Scheme) || !strings.EqualFold(resolved.Host, base.Host) || resolved.Path != expectedPath {
		return "", errors.New("artifact must use its fixed same-origin download path")
	}
	return resolved.String(), nil
}

func downloadCandidate(ctx context.Context, client *http.Client, address, directory, expectedHash string) (string, error) {
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Controller returned status %d", response.StatusCode)
	}
	file, err := os.CreateTemp(directory, ".noderivo-agent-candidate-*")
	if err != nil {
		return "", err
	}
	path := file.Name()
	success := false
	defer func() {
		file.Close()
		if !success {
			os.Remove(path)
		}
	}()
	hash := sha256.New()
	written, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(response.Body, (64<<20)+1))
	if err != nil {
		return "", err
	}
	if written > 64<<20 {
		return "", errors.New("Agent artifact exceeds 64 MiB")
	}
	if !strings.EqualFold(hex.EncodeToString(hash.Sum(nil)), expectedHash) {
		return "", errors.New("Agent artifact checksum mismatch")
	}
	if err := file.Chmod(0755); err != nil {
		return "", err
	}
	if err := file.Sync(); err != nil {
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	success = true
	return path, nil
}

func verifyCandidate(ctx context.Context, path, program, version string) error {
	verifyCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	output, err := exec.CommandContext(verifyCtx, path, "--version").CombinedOutput()
	if err != nil {
		return fmt.Errorf("run candidate: %w", err)
	}
	if strings.TrimSpace(string(output)) != program+" "+version {
		return errors.New("candidate version does not match release manifest")
	}
	return nil
}

func validSHA256(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == sha256.Size
}

func rollback(binary, backup string) error {
	_ = os.Remove(binary)
	return os.Rename(backup, binary)
}

func restartAgent(ctx context.Context) error {
	commandCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return exec.CommandContext(commandCtx, "systemctl", "restart", "noderivo-agent.service").Run()
}
