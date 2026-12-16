// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !unix

package frontend

import "io/fs"

// ownedByMe cannot be checked here; the mode check still applies.
func ownedByMe(fs.FileInfo) bool { return true }
