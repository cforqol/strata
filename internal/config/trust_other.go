// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !unix

package config

import "io/fs"

func ownedByCurrentUser(fs.FileInfo) bool { return true }
