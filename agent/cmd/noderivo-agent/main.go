package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/miaonex/noderivo/agent/internal/client"
	"github.com/miaonex/noderivo/agent/internal/collector"
	"github.com/miaonex/noderivo/agent/internal/config"
	"github.com/miaonex/noderivo/agent/internal/control"
	"github.com/miaonex/noderivo/agent/internal/endpoint"
	"github.com/miaonex/noderivo/agent/internal/proxy"
	agentUpdate "github.com/miaonex/noderivo/agent/internal/update"
	"github.com/miaonex/noderivo/internal/protocol"
)

var version = "0.1.0-dev"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		os.Stdout.WriteString("noderivo-agent " + version + "\n")
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "proxy" {
		if err := runProxy(os.Args[2:]); err != nil {
			slog.Error("proxy failed", "error", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 2 && os.Args[1] == "netns-helper" {
		if err := runNetNSHelper(); err != nil {
			slog.Error("NetNS helper failed", "error", err)
			os.Exit(1)
		}
		return
	}
	flag.CommandLine.SetOutput(os.Stderr)
	cfg, err := config.Parse()
	if err != nil {
		slog.Error("configuration error", "error", err)
		os.Exit(1)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	api := client.New(cfg.ServerURL, cfg.Token, cfg.RequestTimeout)
	source := collector.New(cfg.DockerSocket, cfg.NetNSSocket)
	allowedSockets := make(map[string]struct{})
	for _, path := range strings.Split(os.Getenv("NODERIVO_AGENT_SOCKET_ALLOWLIST"), ",") {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			slog.Error("invalid Agent socket allowlist entry")
			os.Exit(1)
		}
		allowedSockets[path] = struct{}{}
	}
	upgrades := &agentUpdate.Requester{StateDir: cfg.StateDir, CurrentVersion: version}
	if err := upgrades.MarkReady(); err != nil {
		slog.Error("write Agent readiness", "error", err)
		os.Exit(1)
	}
	refreshRequests := make(chan chan reportResult)
	refreshReport := func(requestCtx context.Context) (time.Time, error) {
		result := make(chan reportResult, 1)
		select {
		case refreshRequests <- result:
		case <-requestCtx.Done():
			return time.Time{}, requestCtx.Err()
		}
		select {
		case completed := <-result:
			return completed.sampledAt, completed.err
		case <-requestCtx.Done():
			return time.Time{}, requestCtx.Err()
		}
	}
	go (control.Runner{BaseURL: cfg.ServerURL, Token: cfg.Token, Version: version, HeartbeatInterval: cfg.HeartbeatInterval, InventoryInterval: 10 * time.Minute, CollectInventory: source.CollectInventory, RefreshReport: refreshReport, Dialer: endpoint.Dialer{DockerSocket: cfg.DockerSocket, NetNSSocket: cfg.NetNSSocket, Timeout: 10 * time.Second, SocketAllowlist: allowedSockets}, Upgrades: upgrades}).Run(ctx)
	go heartbeatLoop(ctx, api, cfg.HeartbeatInterval)
	reportLoop(ctx, api, source, cfg.ReportInterval, refreshRequests)
}

func runProxy(args []string) error {
	flags := flag.NewFlagSet("proxy", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	containerID := flags.String("container", "", "Docker container ID")
	port := flags.Int("port", 0, "container TCP port")
	dockerSocket := flags.String("docker-socket", "/var/run/docker.sock", "Docker Unix socket")
	checkOnly := flags.Bool("check", false, "verify that the container service is reachable")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("usage: noderivo-agent proxy --container <id> --port <port>")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	return proxy.Run(ctx, *dockerSocket, *containerID, *port, *checkOnly, os.Stdin, os.Stdout)
}

func heartbeatLoop(ctx context.Context, api *client.Client, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := api.Post(ctx, "/api/v1/agent/heartbeat", protocol.Heartbeat{ProtocolVersion: protocol.Version, AgentVersion: version, SentAt: time.Now().UTC()}); err != nil && ctx.Err() == nil {
			slog.Warn("heartbeat failed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

type reportResult struct {
	sampledAt time.Time
	err       error
}

func reportLoop(ctx context.Context, api *client.Client, source collector.Collector, interval time.Duration, refreshRequests <-chan chan reportResult) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	completed := collectAndReport(ctx, api, source)
	if completed.err != nil && ctx.Err() == nil {
		slog.Warn("report failed", "error", completed.err)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			completed = collectAndReport(ctx, api, source)
			if completed.err != nil && ctx.Err() == nil {
				slog.Warn("report failed", "error", completed.err)
			}
		case result := <-refreshRequests:
			completed = collectAndReport(ctx, api, source)
			result <- completed
		}
	}
}

func collectAndReport(ctx context.Context, api *client.Client, source collector.Collector) reportResult {
	sampled := time.Now().UTC()
	system, metrics, docker, services, ingress := source.Collect()
	reportID, err := newReportID()
	if err == nil {
		err = api.Post(ctx, "/api/v1/agent/report", protocol.Report{ProtocolVersion: protocol.Version, ReportID: reportID, AgentVersion: version, SampledAt: sampled, System: system, Metrics: metrics, Docker: docker, Services: services, Ingress: ingress})
	}
	return reportResult{sampledAt: sampled, err: err}
}

func newReportID() (string, error) {
	value := make([]byte, 24)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value), nil
}
