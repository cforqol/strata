// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build unix

package config

import (
	"os"
	"syscall"
)

// lockFile takes an exclusive advisory lock, waiting for its turn.
func lockFile(path string) (func(), error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- the tool's own state directory
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}
