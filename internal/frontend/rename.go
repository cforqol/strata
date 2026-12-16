// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"io/fs"
	"os"
)

// renameNoReplaceFallback refuses an existing target, then renames. The check
// and the rename are not atomic; it is used only where renameat2 is missing.
func renameNoReplaceFallback(src, dst string) error {
	if _, err := os.Lstat(dst); err == nil {
		return &os.LinkError{Op: "rename", Old: src, New: dst, Err: fs.ErrExist}
	}
	return os.Rename(src, dst)
}
