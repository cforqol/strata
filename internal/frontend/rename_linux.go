// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"errors"

	"golang.org/x/sys/unix"
)

// renameNoReplace moves src to dst and fails with an "exists" error when dst
// exists at that moment (renameat2 RENAME_NOREPLACE), so nothing created
// there during a long extraction is ever replaced. Where the filesystem does
// not support the flag it falls back to a check that is only best effort.
// The bool reports that the best-effort fallback was used.
func renameNoReplace(src, dst string) (bool, error) {
	err := unix.Renameat2(unix.AT_FDCWD, src, unix.AT_FDCWD, dst, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOTSUP) {
		return true, renameNoReplaceFallback(src, dst)
	}
	return false, err
}
