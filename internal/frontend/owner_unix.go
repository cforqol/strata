// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build unix

package frontend

import (
	"io/fs"
	"os"
	"syscall"
)

// ownedByMe reports whether info belongs to the current user.
func ownedByMe(info fs.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}
