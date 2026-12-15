// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !(linux || darwin || freebsd || netbsd || openbsd)

package frontend

import "io"

// rawTerminal is unavailable here: the shell reads plain lines.
func rawTerminal(io.Reader) (func() func(), bool) { return nil, false }

// winWidth is unknown here.
func winWidth(io.Reader) int { return 0 }
