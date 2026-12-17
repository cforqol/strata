// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build unix

package adapter

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// pidAlive reports whether a process exists (EPERM means it does, owned by
// someone else). A zombie, a process that exited but has not been reaped by
// its parent, holds no lock and counts as gone.
func pidAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	if err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	return !isZombie(pid)
}

// isZombie reads the process state from the proc table (Linux); where it is
// unavailable the process is assumed to be alive.
func isZombie(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat") // #nosec G304 -- fixed path with a numeric pid
	if err != nil {
		return false
	}
	// "pid (comm) S ...": comm may contain spaces and parentheses, so cut after the last ')'.
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 || i+2 >= len(s) {
		return false
	}
	return s[i+2] == 'Z'
}
