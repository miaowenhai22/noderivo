package app

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestVersionReportsBuildIdentity(t *testing.T) {
	var output bytes.Buffer
	application := &App{Version: "0.1.0", GitCommit: "0123456789abcdef", BuildTime: "2026-09-23T10:00:00Z", Out: &output}
	if err := application.Run([]string{"version"}); err != nil {
		t.Fatal(err)
	}
	if got, want := output.String(), "noderivo 0.1.0 (commit 0123456789abcdef, built 2026-09-23T10:00:00Z)\n"; got != want {
		t.Fatalf("version output = %q, want %q", got, want)
	}
}

func TestServersPrintsIdentityAndDistinctNetworkEvidence(t *testing.T) {
	var output bytes.Buffer
	hostname, osName, osVersion, agent := "iZ-server", "Alibaba Cloud Linux", "3", "0.1.6"
	item := Server{Name: "示例服务器", Hostname: &hostname, OS: &osName, OSVersion: &osVersion, AgentVersion: &agent, Status: "ONLINE"}
	item.LocalNetwork.PrimaryAddress = &NetworkAddress{Address: "172.16.1.20", Prefix: 24, Family: "ipv4"}
	item.ObservedSource = &struct {
		Address    string    `json:"address"`
		ObservedAt time.Time `json:"observed_at"`
		ChangedAt  time.Time `json:"changed_at"`
	}{Address: "203.0.113.42"}
	if err := writeServers(&output, []Server{item}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"NAME", "HOSTNAME", "LOCAL", "OBSERVED", "示例服务器", "iZ-server", "172.16.1.20", "203.0.113.42", "Alibaba Cloud Linux 3", "online", "0.1.6"} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("servers output %q does not contain %q", output.String(), want)
		}
	}
}

func TestVersionUsesExplicitDevelopmentFallbacks(t *testing.T) {
	var output bytes.Buffer
	if err := (&App{Out: &output}).Run([]string{"--version"}); err != nil {
		t.Fatal(err)
	}
	if got, want := output.String(), "noderivo dev (commit unknown, built unknown)\n"; got != want {
		t.Fatalf("version output = %q, want %q", got, want)
	}
}

func TestResourcesPrintsUnifiedIdentityLocationAndStatus(t *testing.T) {
	var output bytes.Buffer
	items := []Component{{
		ID: "resource-1", Slug: "ssh", Name: "SSH", DisplayName: "示例服务器",
		Kind: "ssh", Status: "UNKNOWN", DisplayStatus: "ONLINE", LocationSummary: "node-a",
		Businesses: []Business{{Slug: "exampleapp", Name: "ExampleApp"}},
	}}
	if err := writeResources(&output, items); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"NAME", "LOCATION", "示例服务器", "node-a", "exampleapp", "online"} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("resources output %q does not contain %q", output.String(), want)
		}
	}
}
