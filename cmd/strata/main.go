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
	sigs := []os.Signal{os.Interrupt, syscall.SIGTERM}
	// A closed terminal cancels the run (and rolls a purge back), unless the
	// caller asked for it to be survived with nohup: Notify would override that.
	if !signal.Ignored(syscall.SIGHUP) {
		sigs = append(sigs, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(context.Background(), sigs...)
	defer stop()
	return frontend.New(out, os.Stderr, version.Version(), version.Commit).Run(ctx, args)
}
