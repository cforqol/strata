// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux

package frontend

// renameNoReplace moves src to dst unless dst exists (best effort off Linux).
func renameNoReplace(src, dst string) (bool, error) { return true, renameNoReplaceFallback(src, dst) }
