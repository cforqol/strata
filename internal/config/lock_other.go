// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !unix

package config

// lockFile is a no-op where advisory locks are unavailable; the overlay is
// still replaced atomically.
func lockFile(string) (func(), error) { return func() {}, nil }
