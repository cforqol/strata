// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !unix

package policy

// FileLock is not enforced on this platform; runs are then not mutually exclusive.
func FileLock(string) (func(), bool, error) { return func() {}, true, nil }
