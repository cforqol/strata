// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build unix

package policy

import (
	"os"
	"path/filepath"
	"syscall"
)

// FileLock takes the exclusive local run lock (plan 8.2 stage 1) without
// waiting. ok=false means another run holds it. The kernel releases the lock
// if the process dies, so a crash never leaves a stale lock behind.
func FileLock(path string) (unlock func(), ok bool, err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, false, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- the lock path is derived from the state directory by the caller
	if err != nil {
		return nil, false, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if err == syscall.EWOULDBLOCK {
			return nil, false, nil
		}
		return nil, false, err
	}
	return func() { _ = f.Close() }, true, nil
}
