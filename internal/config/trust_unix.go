// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build unix

package config

import (
	"io/fs"
	"os"
	"syscall"
)

func ownedByCurrentUser(st fs.FileInfo) bool {
	s, ok := st.Sys().(*syscall.Stat_t)
	return !ok || int(s.Uid) == os.Getuid() || os.Getuid() == 0
}
