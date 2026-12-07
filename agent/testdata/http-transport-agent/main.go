// Test helper: runs the real outbound Agent control and endpoint dialer.
package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/miaonex/noderivo/agent/internal/control"
	"github.com/miaonex/noderivo/agent/internal/endpoint"
)

func main() {
	if len(os.Args) != 3 {
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	(control.Runner{
		BaseURL: os.Args[1], Token: os.Args[2], Version: "http-spike",
		HeartbeatInterval: time.Hour, Dialer: endpoint.Dialer{Timeout: 2 * time.Second}, Logger: logger,
	}).Run(ctx)
}
