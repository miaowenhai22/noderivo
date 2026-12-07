package main

import (
	"fmt"
	"os"

	"github.com/miaonex/noderivo/cli/internal/app"
)

var (
	version   = "dev"
	gitCommit = "unknown"
	buildTime = "unknown"
)

func main() {
	application := &app.App{Version: version, GitCommit: gitCommit, BuildTime: buildTime, In: os.Stdin, Out: os.Stdout, Err: os.Stderr}
	args := os.Args[1:]
	if err := application.Run(args); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	if len(args) > 0 && args[0] != "connect" {
		application.MaybeNotifyUpdate(args)
	}
}
