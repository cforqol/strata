// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build unix

package index

import (
	"os"
	"syscall"
)

// TryLock takes the exclusive background-indexing lock without waiting, so
// at most one detached indexer runs per index. ok is false when another
// holds it. The lock is released by the returned function or process exit.
func (s *Store) TryLock() (unlock func(), ok bool) {
	f, err := os.OpenFile(s.path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return func() {}, false
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return func() {}, false
	}
	return func() { _ = f.Close() }, true
}
