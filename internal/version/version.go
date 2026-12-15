// SPDX-License-Identifier: AGPL-3.0-or-later

// Package version exposes the build version (internal/version/VERSION) and commit.
package version

import (
	_ "embed"
	"strings"
)

//go:embed VERSION
var raw string

// Commit is injected at build time via -ldflags.
var Commit = "unknown"

// Version returns the bare X.Y.Z version.
func Version() string { return strings.TrimSpace(raw) }
