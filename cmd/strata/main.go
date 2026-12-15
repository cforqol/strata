// SPDX-License-Identifier: AGPL-3.0-or-later

// Command strata is a file manager for Borg backups.
package main

import (
	"fmt"
	"os"

	"github.com/cforqol/strata/internal/version"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		fmt.Println("strata", version.Version(), version.Commit)
		return
	}
	fmt.Println("strata: not configured. Run `strata init` to set up.")
}
