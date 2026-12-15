// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux || darwin || freebsd || netbsd || openbsd

package frontend

import (
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// rawTerminal returns a function that puts the terminal behind in into raw
// mode (and gives back the function that restores it), or ok=false when in
// is not a terminal.
func rawTerminal(in io.Reader) (on func() (restore func()), ok bool) {
	f, isFile := in.(*os.File)
	if !isFile {
		return nil, false
	}
	fd := int(f.Fd()) // #nosec G115 -- file descriptors fit int
	orig, err := unix.IoctlGetTermios(fd, ioctlGet)
	if err != nil {
		return nil, false
	}
	return func() func() {
		raw := *orig
		raw.Iflag &^= unix.BRKINT | unix.ICRNL | unix.INPCK | unix.ISTRIP | unix.IXON
		raw.Lflag &^= unix.ECHO | unix.ICANON | unix.IEXTEN | unix.ISIG
		raw.Cc[unix.VMIN], raw.Cc[unix.VTIME] = 1, 0
		if err := unix.IoctlSetTermios(fd, ioctlSet, &raw); err != nil {
			return func() {}
		}
		return func() { _ = unix.IoctlSetTermios(fd, ioctlSet, orig) }
	}, true
}

// winWidth is the terminal's width in columns, or 0 when unknown.
func winWidth(in io.Reader) int {
	f, ok := in.(*os.File)
	if !ok {
		return 0
	}
	ws, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ) // #nosec G115 -- file descriptors fit int
	if err != nil {
		return 0
	}
	return int(ws.Col)
}
