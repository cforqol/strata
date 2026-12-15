// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !unix

package index

// TryLock is a no-op where advisory locks are unavailable; concurrent
// indexers are still safe because writes are serialized by SQLite.
func (s *Store) TryLock() (unlock func(), ok bool) { return func() {}, true }
