// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build darwin || freebsd || netbsd || openbsd

package frontend

import "golang.org/x/sys/unix"

const (
	ioctlGet = unix.TIOCGETA
	ioctlSet = unix.TIOCSETA
)
