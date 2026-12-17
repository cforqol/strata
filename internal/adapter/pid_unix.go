// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build unix

package adapter

import (
	"errors"
	"syscall"
)

// pidAlive reports whether a process exists (EPERM means it does, owned by someone else).
func pidAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
