// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build unix

package frontend

import (
	"context"
	"os"
	"os/exec"
	"syscall"
)

// spawnDetached starts this executable with args in its own session, with no
// terminal, so it outlives the command that scheduled it.
func spawnDetached(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(context.Background(), exe, args...) // #nosec G204 -- our own binary, arguments built by the program
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
