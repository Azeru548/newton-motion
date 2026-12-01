// Command newton is Newton's single binary. main wires the process streams and
// the cancellation signal to iface/cli and forwards its exit code; every other
// decision lives in a package that can be tested without a process.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"newton/internal/iface/cli"
)

// Set via -ldflags "-X main.version=… -X main.commit=… -X main.date=…"
// (decision A12: no internal/version package).
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	os.Exit(cli.Execute(ctx, os.Args[1:], os.Stdout, os.Stderr, cli.BuildInfo{
		Version: version,
		Commit:  commit,
		Date:    date,
	}))
}
