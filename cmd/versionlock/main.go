// Command versionlock sends a project's lockfiles to VersionLock and reports
// which of its dependencies have known vulnerabilities.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/VersionLock/versionlock/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
