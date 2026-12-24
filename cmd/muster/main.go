// Command muster drives a backlog of GitHub issues with coding agents.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/ksysoev/muster/pkg/cmd"
)

const name = "muster"

// version is a variable so that a build can set it with -ldflags "-X main.version=...".
var version = "dev"

// main executes the entry point of the application, delegating to runApp for command execution and lifecycle management.
func main() {
	os.Exit(runApp())
}

// runApp initializes and executes the primary command for the application and manages lifecycle signals gracefully.
// It listens for termination signals (SIGINT, SIGTERM and the SIGHUP of a closed terminal) to clean up the application
// state before exiting.
// Returns 1 if command execution fails due to an error; otherwise, returns 0 for successful execution.
func runApp() int {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()

	// After the first signal the default handling is back, so a second Ctrl-C ends muster at once.
	context.AfterFunc(ctx, cancel)

	command := cmd.InitCommand(cmd.BuildInfo{
		Version: version,
		AppName: name,
	})

	if err := command.ExecuteContext(ctx); err != nil {
		return 1
	}

	return 0
}
