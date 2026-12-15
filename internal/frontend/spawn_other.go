// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !unix

package frontend

// spawnDetached is unavailable here: indexing then happens on demand.
func spawnDetached([]string) error { return nil }
