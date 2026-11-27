// Command ship is the Ship CLI: create, run, fork and drive sandboxes from a terminal, CI or an agent.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/VishiATChoudhary/ship/internal/cli"
)

// version is set at build time: -ldflags "-X main.version=v1.2.3".
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.NewApp(version).Main(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}
