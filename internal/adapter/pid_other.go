// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !unix

package adapter

// pidAlive cannot be checked here; assume the owner lives (the safe answer).
func pidAlive(int) bool { return true }
