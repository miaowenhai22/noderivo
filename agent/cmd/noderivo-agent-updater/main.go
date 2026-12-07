package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	agentUpdate "github.com/miaonex/noderivo/agent/internal/update"
)

var version = "0.1.0-dev"

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		_, _ = os.Stdout.WriteString("noderivo-agent-updater " + version + "\n")
		return
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	updater := agentUpdate.Updater{
		ServerURL:   os.Getenv("NODERIVO_SERVER_URL"),
		StateDir:    valueOr(os.Getenv("NODERIVO_STATE_DIR"), "/var/lib/noderivo-agent"),
		BinaryPath:  valueOr(os.Getenv("NODERIVO_AGENT_BINARY"), "/usr/local/bin/noderivo-agent"),
		UpdaterPath: valueOr(os.Getenv("NODERIVO_UPDATER_BINARY"), "/usr/local/libexec/noderivo-agent-updater"),
	}
	if err := updater.Run(ctx); err != nil {
		log.Printf("Agent upgrade failed: %v", err)
		os.Exit(1)
	}
}

func valueOr(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}
