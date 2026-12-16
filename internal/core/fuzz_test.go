// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"strings"
	"testing"
)

// Parsers of user input must never panic and must keep their promises on any input.

func FuzzNormalizePath(f *testing.F) {
	for _, s := range []string{"", "/", ".", "a/b", "/a//b/", "a/../b", "../..", "a/./b", "\x00", "a\nb", strings.Repeat("a/", 500), "é/ü"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		p, err := NormalizePath(s)
		if err != nil {
			return
		}
		if strings.HasPrefix(p, "/") || strings.Contains(p, "//") || strings.Contains(p, "\x00") {
			t.Fatalf("NormalizePath(%q) = %q: not a clean snapshot-relative path", s, p)
		}
		for _, part := range strings.Split(p, "/") {
			if part == ".." || part == "." {
				t.Fatalf("NormalizePath(%q) = %q keeps a dot segment", s, p)
			}
		}
		if again, err := NormalizePath(p); err != nil || again != p {
			t.Fatalf("NormalizePath is not idempotent: %q -> %q -> %q (%v)", s, p, again, err)
		}
	})
}
