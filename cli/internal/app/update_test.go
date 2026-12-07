package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type noticeWriter chan string

func (writer noticeWriter) Write(value []byte) (int, error) {
	writer <- string(value)
	return len(value), nil
}

func TestUpdateCheckReportsCurrentAndLatest(t *testing.T) {
	artifact := updateTestBinary("0.1.4", false)
	server := updateTestServer(t, artifact, sha256Hex(artifact), int64(len(artifact)), http.StatusOK)
	defer server.Close()
	var output bytes.Buffer
	application := &App{Version: "0.1.3", Out: &output, UpdateBaseURL: server.URL, UpdateStatePath: filepath.Join(t.TempDir(), "state.json")}

	if err := application.Run([]string{"update", "check"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Current:\nv0.1.3", "Latest:\nv0.1.4", "Update available:\nyes"} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("update check output %q does not contain %q", output.String(), want)
		}
	}

	output.Reset()
	if err := application.Run([]string{"update", "check", "--json"}); err != nil {
		t.Fatal(err)
	}
	var result updateCheckResult
	if err := json.Unmarshal(output.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.Current != "v0.1.3" || result.Latest != "v0.1.4" || !result.UpdateAvailable {
		t.Fatalf("result = %#v", result)
	}
}

func TestStandaloneUpdateReplacesAtomicallyAndKeepsRecoveryBinary(t *testing.T) {
	directory := t.TempDir()
	executable := filepath.Join(directory, "noderivo")
	oldBinary := updateTestBinary("0.1.3", false)
	newBinary := updateTestBinary("0.1.4", false)
	if err := os.WriteFile(executable, oldBinary, 0o751); err != nil {
		t.Fatal(err)
	}
	server := updateTestServer(t, newBinary, sha256Hex(newBinary), int64(len(newBinary)), http.StatusOK)
	defer server.Close()
	var output bytes.Buffer
	application := &App{
		Version: "0.1.3", Out: &output, UpdateBaseURL: server.URL,
		ExecutablePath: executable, UpdateStatePath: filepath.Join(directory, "state.json"), Context: context.Background(),
	}

	if err := application.Run([]string{"update"}); err != nil {
		t.Fatal(err)
	}
	if got := mustReadFile(t, executable); !bytes.Equal(got, newBinary) {
		t.Fatal("installed binary does not match verified artifact")
	}
	if got := mustReadFile(t, executable+".previous"); !bytes.Equal(got, oldBinary) {
		t.Fatal("recovery binary does not contain the previous CLI")
	}
	info, err := os.Stat(executable)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o751 {
		t.Fatalf("installed mode = %o", info.Mode().Perm())
	}
	if !strings.Contains(output.String(), "v0.1.3 → v0.1.4") {
		t.Fatalf("output = %q", output.String())
	}
}

func TestChecksumMismatchAndDownloadFailureKeepCurrentBinary(t *testing.T) {
	for _, test := range []struct {
		name           string
		checksum       string
		downloadStatus int
	}{
		{name: "checksum mismatch", checksum: strings.Repeat("0", 64), downloadStatus: http.StatusOK},
		{name: "download failure", checksum: sha256Hex(updateTestBinary("0.1.4", false)), downloadStatus: http.StatusNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			executable := filepath.Join(directory, "noderivo")
			oldBinary := updateTestBinary("0.1.3", false)
			newBinary := updateTestBinary("0.1.4", false)
			if err := os.WriteFile(executable, oldBinary, 0o755); err != nil {
				t.Fatal(err)
			}
			server := updateTestServer(t, newBinary, test.checksum, int64(len(newBinary)), test.downloadStatus)
			defer server.Close()
			application := &App{Version: "0.1.3", Out: &bytes.Buffer{}, UpdateBaseURL: server.URL, ExecutablePath: executable, UpdateStatePath: filepath.Join(directory, "state.json")}

			if err := application.Run([]string{"update"}); err == nil {
				t.Fatal("update unexpectedly succeeded")
			}
			if got := mustReadFile(t, executable); !bytes.Equal(got, oldBinary) {
				t.Fatal("current CLI changed after failed update")
			}
		})
	}
}

func TestPostReplacementVerificationFailureRestoresCurrentBinary(t *testing.T) {
	directory := t.TempDir()
	executable := filepath.Join(directory, "noderivo")
	oldBinary := updateTestBinary("0.1.3", false)
	newBinary := updateTestBinary("0.1.4", true)
	if err := os.WriteFile(executable, oldBinary, 0o755); err != nil {
		t.Fatal(err)
	}
	server := updateTestServer(t, newBinary, sha256Hex(newBinary), int64(len(newBinary)), http.StatusOK)
	defer server.Close()
	application := &App{Version: "0.1.3", Out: &bytes.Buffer{}, UpdateBaseURL: server.URL, ExecutablePath: executable, UpdateStatePath: filepath.Join(directory, "state.json")}

	err := application.Run([]string{"update"})
	if err == nil || !strings.Contains(err.Error(), "previous CLI restored") {
		t.Fatalf("error = %v", err)
	}
	if got := mustReadFile(t, executable); !bytes.Equal(got, oldBinary) {
		t.Fatal("previous CLI was not restored")
	}
}

func TestDownloadedVersionMismatchKeepsCurrentBinary(t *testing.T) {
	directory := t.TempDir()
	executable := filepath.Join(directory, "noderivo")
	oldBinary := updateTestBinary("0.1.3", false)
	wrongBinary := updateTestBinary("9.9.9", false)
	if err := os.WriteFile(executable, oldBinary, 0o755); err != nil {
		t.Fatal(err)
	}
	server := updateTestServer(t, wrongBinary, sha256Hex(wrongBinary), int64(len(wrongBinary)), http.StatusOK)
	defer server.Close()
	application := &App{Version: "0.1.3", Out: &bytes.Buffer{}, UpdateBaseURL: server.URL, ExecutablePath: executable}

	err := application.Run([]string{"update"})
	if err == nil || !strings.Contains(err.Error(), "verify downloaded CLI") {
		t.Fatalf("error = %v", err)
	}
	if got := mustReadFile(t, executable); !bytes.Equal(got, oldBinary) {
		t.Fatal("current CLI changed after downloaded version mismatch")
	}
}

func TestReplacementFailureKeepsCurrentBinaryAndRecoveryCopy(t *testing.T) {
	directory := t.TempDir()
	executable := filepath.Join(directory, "noderivo")
	oldBinary := updateTestBinary("0.1.3", false)
	newBinary := updateTestBinary("0.1.4", false)
	if err := os.WriteFile(executable, oldBinary, 0o755); err != nil {
		t.Fatal(err)
	}
	server := updateTestServer(t, newBinary, sha256Hex(newBinary), int64(len(newBinary)), http.StatusOK)
	defer server.Close()
	application := &App{
		Version: "0.1.3", Out: &bytes.Buffer{}, UpdateBaseURL: server.URL,
		ExecutablePath: executable, UpdateStatePath: filepath.Join(directory, "state.json"),
		replaceFile: func(_, _ string) error { return os.ErrPermission },
	}

	err := application.Run([]string{"update"})
	if err == nil || !strings.Contains(err.Error(), "current CLI is unchanged") {
		t.Fatalf("error = %v", err)
	}
	if got := mustReadFile(t, executable); !bytes.Equal(got, oldBinary) {
		t.Fatal("current CLI changed after replacement failure")
	}
	if got := mustReadFile(t, executable+".previous"); !bytes.Equal(got, oldBinary) {
		t.Fatal("replacement failure did not preserve recovery copy")
	}
}

func TestPackageManagerInstallIsNotOverwritten(t *testing.T) {
	application := &App{Version: "0.1.3", Out: &bytes.Buffer{}, ExecutablePath: "/opt/homebrew/Cellar/noderivo/0.1.3/bin/noderivo"}
	err := application.Run([]string{"update"})
	if err == nil || !strings.Contains(err.Error(), "brew upgrade noderivo") {
		t.Fatalf("error = %v", err)
	}
}

func TestManifestFailureKeepsCurrentBinary(t *testing.T) {
	directory := t.TempDir()
	executable := filepath.Join(directory, "noderivo")
	oldBinary := updateTestBinary("0.1.3", false)
	if err := os.WriteFile(executable, oldBinary, 0o755); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	application := &App{Version: "0.1.3", Out: &bytes.Buffer{}, UpdateBaseURL: server.URL, ExecutablePath: executable}

	if err := application.Run([]string{"update"}); err == nil {
		t.Fatal("update unexpectedly succeeded")
	}
	if got := mustReadFile(t, executable); !bytes.Equal(got, oldBinary) {
		t.Fatal("current CLI changed after manifest failure")
	}
}

func TestManifestCannotSelectCrossOriginArtifact(t *testing.T) {
	manifestURL, _ := urlParseForTest("https://deck.example.com/cli-release.json")
	for _, raw := range []string{"https://evil.example/cli", "//evil.example/cli", "/other/cli", "/downloads/../evil", "/downloads/%2e%2e/evil"} {
		if _, err := trustedArtifactURL(manifestURL, raw); err == nil {
			t.Fatalf("trustedArtifactURL accepted %q", raw)
		}
	}
}

func TestUpdateNotificationChecksAtMostOncePerDayAndIsNonFatal(t *testing.T) {
	artifact := updateTestBinary("0.1.4", false)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != cliReleaseManifestPath {
			http.NotFound(w, r)
			return
		}
		writeUpdateManifest(t, w, artifact, sha256Hex(artifact), int64(len(artifact)))
	}))
	defer server.Close()
	now := time.Date(2026, 9, 24, 2, 0, 0, 0, time.UTC)
	var notices bytes.Buffer
	application := &App{
		Version: "0.1.3", Err: &notices, UpdateBaseURL: server.URL,
		UpdateStatePath: filepath.Join(t.TempDir(), "state.json"), Now: func() time.Time { return now },
	}

	application.MaybeNotifyUpdate([]string{"resources"})
	application.MaybeNotifyUpdate([]string{"businesses"})
	if requests.Load() != 1 {
		t.Fatalf("manifest requests = %d, want 1", requests.Load())
	}
	if strings.Count(notices.String(), "Noderivo CLI v0.1.4 is available") != 1 {
		t.Fatalf("notices = %q", notices.String())
	}
	now = now.Add(25 * time.Hour)
	application.MaybeNotifyUpdate([]string{"resources"})
	if requests.Load() != 2 || strings.Count(notices.String(), "Noderivo CLI v0.1.4 is available") != 2 {
		t.Fatalf("requests=%d notices=%q", requests.Load(), notices.String())
	}

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer failing.Close()
	silent := &App{Version: "0.1.3", Err: &bytes.Buffer{}, UpdateBaseURL: failing.URL, UpdateStatePath: filepath.Join(t.TempDir(), "state.json")}
	silent.MaybeNotifyUpdate([]string{"resources"})
	if silent.Err.(*bytes.Buffer).Len() != 0 {
		t.Fatal("failed background check was not silent")
	}
}

func TestFailedNotificationCheckRetriesAndDoesNotHideNewRelease(t *testing.T) {
	artifact := updateTestBinary("0.1.4", false)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			http.Error(w, "temporary failure", http.StatusServiceUnavailable)
			return
		}
		writeUpdateManifest(t, w, artifact, sha256Hex(artifact), int64(len(artifact)))
	}))
	defer server.Close()
	now := time.Date(2026, 10, 13, 2, 0, 0, 0, time.UTC)
	var notices bytes.Buffer
	application := &App{
		Version: "0.1.3", Err: &notices, UpdateBaseURL: server.URL,
		UpdateStatePath: filepath.Join(t.TempDir(), "state.json"), Now: func() time.Time { return now },
	}
	application.MaybeNotifyUpdate([]string{"resources"})
	application.MaybeNotifyUpdate([]string{"resources"})
	if requests.Load() != 1 || notices.Len() != 0 {
		t.Fatalf("during failure: requests=%d notices=%q", requests.Load(), notices.String())
	}
	now = now.Add(failedCheckInterval + time.Second)
	application.MaybeNotifyUpdate([]string{"resources"})
	if requests.Load() != 2 || !strings.Contains(notices.String(), "v0.1.4") {
		t.Fatalf("after retry: requests=%d notices=%q", requests.Load(), notices.String())
	}
}

func TestRelayConnectNotifiesWhileTunnelIsReady(t *testing.T) {
	artifact := updateTestBinary("0.1.4", false)
	server := updateTestServer(t, artifact, sha256Hex(artifact), int64(len(artifact)), http.StatusOK)
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	transport := &cancellationTransport{
		tunnel:  &cancellationTunnel{done: make(chan error), stopped: make(chan struct{})},
		started: make(chan struct{}),
	}
	var output bytes.Buffer
	notices := make(noticeWriter, 1)
	application := &App{
		Version: "0.1.3", Out: &output, Err: notices, Context: ctx, Transport: transport,
		UpdateBaseURL: server.URL, UpdateStatePath: filepath.Join(t.TempDir(), "state.json"),
	}
	var plan ConnectPlan
	plan.Transport.Type = "relay"
	result := make(chan error, 1)
	go func() { result <- application.relayTunnel(&Client{}, plan, 0, false) }()
	select {
	case <-transport.started:
	case <-time.After(time.Second):
		t.Fatal("tunnel did not start")
	}
	select {
	case notice := <-notices:
		if !strings.Contains(notice, "v0.1.4") {
			t.Fatalf("notice = %q", notice)
		}
	case err := <-result:
		t.Fatalf("tunnel exited before update notice: %v", err)
	case <-time.After(time.Second):
		t.Fatal("ready tunnel did not show update notice")
	}
	if !strings.Contains(output.String(), "Connection ready") {
		t.Fatalf("ready output = %q", output.String())
	}
	cancel()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}

func TestVersionComparison(t *testing.T) {
	for _, test := range []struct {
		current, latest string
		want            bool
	}{
		{"0.1.3", "0.1.4", true}, {"v0.1.4", "0.1.4", false}, {"0.2.0", "0.1.9", false}, {"1.0.0", "2.0.0", true},
	} {
		got, err := newerVersion(test.current, test.latest)
		if err != nil || got != test.want {
			t.Fatalf("newerVersion(%q,%q) = %v,%v", test.current, test.latest, got, err)
		}
	}
	if _, err := newerVersion("dev", "0.1.4"); err == nil {
		t.Fatal("development version unexpectedly accepted")
	}
}

func updateTestServer(t *testing.T, artifact []byte, checksum string, size int64, downloadStatus int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case cliReleaseManifestPath:
			writeUpdateManifest(t, w, artifact, checksum, size)
		case "/downloads/noderivo-test":
			w.WriteHeader(downloadStatus)
			if downloadStatus == http.StatusOK {
				_, _ = w.Write(artifact)
			}
		default:
			http.NotFound(w, r)
		}
	}))
}

func writeUpdateManifest(t *testing.T, w http.ResponseWriter, _ []byte, checksum string, size int64) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(cliReleaseManifest{
		Version: "0.1.4", ReleasedAt: "2026-09-24T02:00:00Z",
		Artifacts: map[string]cliArtifact{runtime.GOOS + "-" + runtime.GOARCH: {URL: "/downloads/noderivo-test", SHA256: checksum, Size: size}},
	})
}

func updateTestBinary(version string, failAfterInstall bool) []byte {
	condition := ""
	if failAfterInstall {
		condition = "case \"$0\" in */.noderivo-update-*) ;; *) exit 23 ;; esac\n"
	}
	return []byte(fmt.Sprintf("#!/bin/sh\n%sif [ \"${1:-}\" = version ]; then echo 'noderivo %s (commit test, built test)'; exit 0; fi\nexit 2\n# padding-padding-padding-padding-padding-padding-padding\n", condition, version))
}

func sha256Hex(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func urlParseForTest(raw string) (*url.URL, error) {
	return url.Parse(raw)
}
