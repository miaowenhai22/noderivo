package app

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
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	cliReleaseManifestPath = "/cli-release.json"
	updateCheckInterval    = 24 * time.Hour
	failedCheckInterval    = 10 * time.Minute
	backgroundCheckTimeout = 1500 * time.Millisecond
	explicitCheckTimeout   = 5 * time.Second
	updateDownloadTimeout  = 2 * time.Minute
	maxManifestBytes       = 1 << 20
	maxArtifactBytes       = 100 << 20
	minArtifactBytes       = 64
)

type cliReleaseManifest struct {
	Version    string                 `json:"version"`
	ReleasedAt string                 `json:"released_at"`
	Artifacts  map[string]cliArtifact `json:"artifacts"`
}

type cliArtifact struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size,omitempty"`
}

type updateState struct {
	Server         string    `json:"server"`
	LastCheck      time.Time `json:"last_check"`
	LastFailure    time.Time `json:"last_failure,omitempty"`
	LatestVersion  string    `json:"latest_version"`
	LastNotifiedAt time.Time `json:"last_notified_at,omitempty"`
}

type updateCheckResult struct {
	Current         string `json:"current"`
	Latest          string `json:"latest"`
	UpdateAvailable bool   `json:"update_available"`
	InstallMethod   string `json:"install_method"`
}

func (a *App) updateCommand(args []string) error {
	if len(args) > 0 && args[0] == "check" {
		jsonOutput, err := parseJSONOnly(args, "noderivo update check [--json]")
		if err != nil {
			return err
		}
		return a.checkUpdate(jsonOutput)
	}
	if len(args) != 0 {
		return errors.New("usage: noderivo update | noderivo update check [--json]")
	}
	return a.installUpdate()
}

func (a *App) checkUpdate(jsonOutput bool) error {
	baseURL, err := a.updateServer()
	if err != nil {
		return err
	}
	manifest, _, err := a.fetchReleaseManifest(a.context(), baseURL, explicitCheckTimeout)
	if err != nil {
		return err
	}
	available, err := newerVersion(a.Version, manifest.Version)
	if err != nil {
		return err
	}
	result := updateCheckResult{
		Current: displayVersion(a.Version), Latest: displayVersion(manifest.Version),
		UpdateAvailable: available, InstallMethod: detectInstallMethod(a.executablePath()),
	}
	a.rememberUpdateCheck(baseURL, manifest.Version)
	if jsonOutput {
		return json.NewEncoder(a.Out).Encode(result)
	}
	fmt.Fprintf(a.Out, "Current:\n%s\n\nLatest:\n%s\n\nUpdate available:\n%s\n", result.Current, result.Latest, yesNo(result.UpdateAvailable))
	return nil
}

func (a *App) installUpdate() error {
	executable := a.executablePath()
	method := detectInstallMethod(executable)
	if method == "package-manager" {
		return errors.New("this Noderivo CLI is managed by Homebrew; use `brew upgrade noderivo`")
	}
	if method != "standalone" {
		return errors.New("unable to identify a supported standalone Noderivo CLI installation")
	}
	baseURL, err := a.updateServer()
	if err != nil {
		return err
	}
	manifest, manifestURL, err := a.fetchReleaseManifest(a.context(), baseURL, explicitCheckTimeout)
	if err != nil {
		return err
	}
	available, err := newerVersion(a.Version, manifest.Version)
	if err != nil {
		return err
	}
	if !available {
		fmt.Fprintf(a.Out, "Noderivo CLI is already up to date: %s\n", displayVersion(a.Version))
		a.rememberUpdateCheck(baseURL, manifest.Version)
		return nil
	}
	artifact, ok := manifest.Artifacts[runtime.GOOS+"-"+runtime.GOARCH]
	if !ok {
		return fmt.Errorf("Noderivo CLI update is not available for %s-%s", runtime.GOOS, runtime.GOARCH)
	}
	artifactURL, err := trustedArtifactURL(manifestURL, artifact.URL)
	if err != nil {
		return err
	}
	if err := validateArtifact(artifact); err != nil {
		return err
	}

	currentInfo, err := os.Stat(executable)
	if err != nil {
		return fmt.Errorf("inspect current CLI: %w", err)
	}
	directory := filepath.Dir(executable)
	temporary, err := os.CreateTemp(directory, ".noderivo-update-*")
	if err != nil {
		return fmt.Errorf("prepare CLI update beside %s: %w", executable, err)
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()

	if err := a.downloadArtifact(a.context(), artifactURL, artifact, temporary); err != nil {
		_ = temporary.Close()
		return err
	}
	mode := currentInfo.Mode().Perm()
	if mode&0o111 == 0 {
		mode |= 0o111
	}
	if err := temporary.Chmod(mode); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("make downloaded CLI executable: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return fmt.Errorf("sync downloaded CLI: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close downloaded CLI: %w", err)
	}
	if err := verifyBinaryVersion(temporaryPath, manifest.Version); err != nil {
		return fmt.Errorf("verify downloaded CLI: %w", err)
	}

	backupPath := executable + ".previous"
	if err := createBinaryBackup(executable, backupPath, currentInfo.Mode().Perm()); err != nil {
		return fmt.Errorf("preserve current CLI: %w", err)
	}
	if err := a.replaceDownloadedBinary(temporaryPath, executable); err != nil {
		return fmt.Errorf("replace CLI atomically: %w (current CLI is unchanged; recovery copy: %s)", err, backupPath)
	}
	if err := syncDirectory(directory); err != nil {
		if restoreErr := restoreBinary(backupPath, executable); restoreErr != nil {
			return fmt.Errorf("sync installed CLI: %v; restore failed: %v", err, restoreErr)
		}
		return fmt.Errorf("sync installed CLI: %w; previous CLI restored", err)
	}
	if err := verifyBinaryVersion(executable, manifest.Version); err != nil {
		if restoreErr := restoreBinary(backupPath, executable); restoreErr != nil {
			return fmt.Errorf("verify installed CLI: %v; restore failed: %v", err, restoreErr)
		}
		return fmt.Errorf("verify installed CLI: %w; previous CLI restored", err)
	}

	a.rememberUpdateCheck(baseURL, manifest.Version)
	fmt.Fprintf(a.Out, "Updated Noderivo CLI:\n%s → %s\n", displayVersion(a.Version), displayVersion(manifest.Version))
	return nil
}

func (a *App) replaceDownloadedBinary(source, destination string) error {
	if a.replaceFile != nil {
		return a.replaceFile(source, destination)
	}
	return os.Rename(source, destination)
}

// MaybeNotifyUpdate performs a cached, best-effort check while the user's
// command is running or after it succeeds. It never changes its exit status.
func (a *App) MaybeNotifyUpdate(args []string) {
	if len(args) == 0 || os.Getenv("NODERIVO_SKIP_UPDATE_CHECK") == "1" || args[0] == "update" || containsArg(args, "--json") || a.Err == nil {
		return
	}
	baseURL, err := a.updateServer()
	if err != nil {
		return
	}
	now := a.now()
	state, _ := a.readUpdateState()
	if state.Server != baseURL {
		state = updateState{Server: baseURL}
	}
	if state.Server == baseURL && !state.LastCheck.IsZero() && now.Sub(state.LastCheck) < updateCheckInterval {
		if available, compareErr := newerVersion(a.Version, state.LatestVersion); compareErr == nil && available && (state.LastNotifiedAt.IsZero() || now.Sub(state.LastNotifiedAt) >= updateCheckInterval) {
			a.writeUpdateNotification(state.LatestVersion)
			state.LastNotifiedAt = now
			_ = a.writeUpdateState(state)
		}
		return
	}
	if state.Server == baseURL && !state.LastFailure.IsZero() && now.Sub(state.LastFailure) < failedCheckInterval {
		return
	}
	manifest, _, fetchErr := a.fetchReleaseManifest(a.context(), baseURL, backgroundCheckTimeout)
	state.Server = baseURL
	if fetchErr != nil {
		state.LastFailure = now
		_ = a.writeUpdateState(state)
		return
	}
	state.LastCheck, state.LastFailure, state.LatestVersion = now, time.Time{}, manifest.Version
	if available, compareErr := newerVersion(a.Version, manifest.Version); compareErr == nil && available && (state.LastNotifiedAt.IsZero() || now.Sub(state.LastNotifiedAt) >= updateCheckInterval) {
		a.writeUpdateNotification(manifest.Version)
		state.LastNotifiedAt = now
	}
	_ = a.writeUpdateState(state)
}

func (a *App) writeUpdateNotification(version string) {
	fmt.Fprintf(a.Err, "\nNoderivo CLI %s is available (current %s). Run `%s` to upgrade.\n", displayVersion(version), displayVersion(a.Version), a.updateHint())
}

func (a *App) updateHint() string {
	if detectInstallMethod(a.executablePath()) == "package-manager" {
		return "brew upgrade noderivo"
	}
	if os.Geteuid() != 0 {
		if info, err := os.Stat(a.executablePath()); err == nil {
			if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Uid == 0 {
				return "sudo noderivo update"
			}
		}
	}
	return "noderivo update"
}

func (a *App) fetchReleaseManifest(parent context.Context, baseURL string, timeout time.Duration) (cliReleaseManifest, *url.URL, error) {
	manifestURL, err := url.Parse(strings.TrimRight(baseURL, "/") + cliReleaseManifestPath)
	if err != nil {
		return cliReleaseManifest{}, nil, fmt.Errorf("build release manifest URL: %w", err)
	}
	if !secureUpdateURL(manifestURL) {
		return cliReleaseManifest{}, nil, errors.New("Noderivo CLI updates require HTTPS")
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, manifestURL.String(), nil)
	if err != nil {
		return cliReleaseManifest{}, nil, err
	}
	req.Header.Set("Accept", "application/json")
	response, err := a.updateClient(timeout).Do(req)
	if err != nil {
		return cliReleaseManifest{}, nil, fmt.Errorf("fetch CLI release manifest: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return cliReleaseManifest{}, nil, fmt.Errorf("fetch CLI release manifest: HTTP %d", response.StatusCode)
	}
	limited := io.LimitReader(response.Body, maxManifestBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return cliReleaseManifest{}, nil, fmt.Errorf("read CLI release manifest: %w", err)
	}
	if len(data) == 0 || len(data) > maxManifestBytes {
		return cliReleaseManifest{}, nil, errors.New("CLI release manifest has an invalid size")
	}
	var manifest cliReleaseManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return cliReleaseManifest{}, nil, fmt.Errorf("decode CLI release manifest: %w", err)
	}
	if _, err := parseVersion(manifest.Version); err != nil {
		return cliReleaseManifest{}, nil, fmt.Errorf("invalid CLI release version: %w", err)
	}
	if _, err := time.Parse(time.RFC3339, manifest.ReleasedAt); err != nil {
		return cliReleaseManifest{}, nil, errors.New("CLI release manifest has an invalid released_at")
	}
	if manifest.Artifacts == nil {
		return cliReleaseManifest{}, nil, errors.New("CLI release manifest has no artifacts")
	}
	return manifest, manifestURL, nil
}

func (a *App) downloadArtifact(parent context.Context, artifactURL *url.URL, artifact cliArtifact, output *os.File) error {
	ctx, cancel := context.WithTimeout(parent, updateDownloadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, artifactURL.String(), nil)
	if err != nil {
		return err
	}
	response, err := a.updateClient(updateDownloadTimeout).Do(req)
	if err != nil {
		return fmt.Errorf("download CLI artifact: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("download CLI artifact: HTTP %d", response.StatusCode)
	}
	hash := sha256.New()
	written, err := io.Copy(io.MultiWriter(output, hash), io.LimitReader(response.Body, maxArtifactBytes+1))
	if err != nil {
		return fmt.Errorf("download CLI artifact: %w", err)
	}
	if written < minArtifactBytes || written > maxArtifactBytes {
		return fmt.Errorf("downloaded CLI artifact has invalid size %d", written)
	}
	if artifact.Size > 0 && written != artifact.Size {
		return fmt.Errorf("downloaded CLI artifact size mismatch: got %d, want %d", written, artifact.Size)
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	if !strings.EqualFold(actual, artifact.SHA256) {
		return errors.New("downloaded CLI artifact SHA256 mismatch; refusing to install")
	}
	return nil
}

func trustedArtifactURL(manifestURL *url.URL, raw string) (*url.URL, error) {
	artifact, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || artifact.IsAbs() || artifact.Host != "" || artifact.User != nil || artifact.RawQuery != "" || artifact.Fragment != "" {
		return nil, errors.New("CLI release artifact URL must be a same-origin path")
	}
	if !strings.HasPrefix(artifact.Path, "/downloads/noderivo-") || path.Clean(artifact.Path) != artifact.Path || strings.Contains(strings.ToLower(artifact.EscapedPath()), "%2e") {
		return nil, errors.New("CLI release artifact URL is outside the trusted downloads path")
	}
	resolved := manifestURL.ResolveReference(artifact)
	if resolved.Scheme != manifestURL.Scheme || resolved.Host != manifestURL.Host || !secureUpdateURL(resolved) {
		return nil, errors.New("CLI release artifact URL is not trusted")
	}
	return resolved, nil
}

func validateArtifact(artifact cliArtifact) error {
	if artifact.Size < 0 || artifact.Size > maxArtifactBytes {
		return errors.New("CLI release artifact has an invalid size")
	}
	checksum := strings.TrimSpace(artifact.SHA256)
	decoded, err := hex.DecodeString(checksum)
	if err != nil || len(decoded) != sha256.Size {
		return errors.New("CLI release artifact has an invalid SHA256")
	}
	return nil
}

func verifyBinaryVersion(binary, expected string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, binary, "version")
	command.Env = append(os.Environ(), "NODERIVO_SKIP_UPDATE_CHECK=1")
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("run version: %w", err)
	}
	fields := strings.Fields(string(output))
	if len(fields) < 2 || fields[0] != "noderivo" || displayVersion(fields[1]) != displayVersion(expected) {
		return fmt.Errorf("reported version %q, want %s", strings.TrimSpace(string(output)), displayVersion(expected))
	}
	return nil
}

func createBinaryBackup(source, destination string, mode os.FileMode) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	temporary, err := os.CreateTemp(filepath.Dir(destination), ".noderivo-previous-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if _, err := io.Copy(temporary, input); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Chmod(mode); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, destination); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(destination))
}

func restoreBinary(backup, destination string) error {
	if err := os.Rename(backup, destination); err != nil {
		return err
	}
	return syncDirectory(filepath.Dir(destination))
}

func syncDirectory(directory string) error {
	handle, err := os.Open(directory)
	if err != nil {
		return err
	}
	defer handle.Close()
	return handle.Sync()
}

func (a *App) updateServer() (string, error) {
	if strings.TrimSpace(a.UpdateBaseURL) != "" {
		return normalizeServer(a.UpdateBaseURL)
	}
	if cfg, err := LoadConfig(); err == nil {
		return normalizeServer(cfg.Server)
	}
	return defaultServer()
}

func (a *App) updateClient(timeout time.Duration) *http.Client {
	if a.UpdateHTTPClient != nil {
		return a.UpdateHTTPClient
	}
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return errors.New("CLI update redirects are not allowed")
		},
	}
}

func (a *App) executablePath() string {
	if strings.TrimSpace(a.ExecutablePath) != "" {
		return filepath.Clean(a.ExecutablePath)
	}
	value, err := os.Executable()
	if err != nil {
		return ""
	}
	if resolved, resolveErr := filepath.EvalSymlinks(value); resolveErr == nil {
		value = resolved
	}
	return filepath.Clean(value)
}

func detectInstallMethod(executable string) string {
	if executable == "" || !filepath.IsAbs(executable) {
		return "unknown"
	}
	clean := filepath.ToSlash(filepath.Clean(executable))
	if strings.Contains(clean, "/Cellar/") || strings.Contains(clean, "/homebrew/Cellar/") || strings.Contains(clean, "/.linuxbrew/Cellar/") {
		return "package-manager"
	}
	return "standalone"
}

func (a *App) statePath() (string, error) {
	if strings.TrimSpace(a.UpdateStatePath) != "" {
		return filepath.Clean(a.UpdateStatePath), nil
	}
	root, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(root, "noderivo", "update-state.json"), nil
}

func (a *App) readUpdateState() (updateState, error) {
	statePath, err := a.statePath()
	if err != nil {
		return updateState{}, err
	}
	data, err := os.ReadFile(statePath)
	if err != nil {
		return updateState{}, err
	}
	var state updateState
	if err := json.Unmarshal(data, &state); err != nil {
		return updateState{}, err
	}
	return state, nil
}

func (a *App) writeUpdateState(state updateState) error {
	statePath, err := a.statePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(statePath), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(statePath), ".update-state-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if err := temporary.Chmod(0o600); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(append(data, '\n')); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryPath, statePath)
}

func (a *App) rememberUpdateCheck(server, latest string) {
	state, _ := a.readUpdateState()
	state.Server, state.LatestVersion, state.LastCheck = server, latest, a.now()
	state.LastFailure = time.Time{}
	_ = a.writeUpdateState(state)
}

func (a *App) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func secureUpdateURL(value *url.URL) bool {
	if value == nil || value.User != nil || value.Host == "" {
		return false
	}
	if value.Scheme == "https" {
		return true
	}
	host := value.Hostname()
	return value.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1")
}

func parseVersion(raw string) ([3]int, error) {
	var parsed [3]int
	value := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	parts := strings.Split(value, ".")
	if len(parts) != 3 {
		return parsed, fmt.Errorf("%q is not a stable semantic version", raw)
	}
	for index, part := range parts {
		if part == "" || (len(part) > 1 && part[0] == '0') {
			return parsed, fmt.Errorf("%q is not a stable semantic version", raw)
		}
		number, err := strconv.Atoi(part)
		if err != nil || number < 0 {
			return parsed, fmt.Errorf("%q is not a stable semantic version", raw)
		}
		parsed[index] = number
	}
	return parsed, nil
}

func newerVersion(current, latest string) (bool, error) {
	currentParts, err := parseVersion(current)
	if err != nil {
		return false, fmt.Errorf("current CLI version cannot be updated: %w", err)
	}
	latestParts, err := parseVersion(latest)
	if err != nil {
		return false, err
	}
	for index := range currentParts {
		if latestParts[index] != currentParts[index] {
			return latestParts[index] > currentParts[index], nil
		}
	}
	return false, nil
}

func displayVersion(version string) string {
	value := strings.TrimSpace(version)
	if strings.HasPrefix(value, "v") {
		return value
	}
	return "v" + value
}

func yesNo(value bool) string {
	if value {
		return "yes"
	}
	return "no"
}

func containsArg(args []string, target string) bool {
	for _, item := range args {
		if item == target {
			return true
		}
	}
	return false
}
