// SPDX-License-Identifier: AGPL-3.0-or-later

// Command strata is a file manager for Borg backups.
package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/cforqol/strata/internal/frontend"
	"github.com/cforqol/strata/internal/version"
)

// exit is replaced in tests.
var exit = os.Exit

func main() { exit(run(os.Args[1:], os.Stdout)) }

// run executes the CLI and returns the process exit code.
func run(args []string, out io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	return frontend.New(out, os.Stderr, version.Version(), version.Commit).Run(ctx, args)
}
