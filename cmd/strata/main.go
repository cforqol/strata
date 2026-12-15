// SPDX-License-Identifier: AGPL-3.0-or-later

// Command strata is a file manager for Borg backups.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/cforqol/strata/internal/version"
)

// exit is replaced in tests.
var exit = os.Exit

func main() { exit(run(os.Args[1:], os.Stdout)) }

// run executes the CLI and returns the process exit code.
func run(args []string, out io.Writer) int {
	if len(args) > 0 && args[0] == "--version" {
		_, _ = fmt.Fprintln(out, "strata", version.Version(), version.Commit)
		return 0
	}
	_, _ = fmt.Fprintln(out, "strata: not configured. Run `strata init` to set up.")
	return 0
}
