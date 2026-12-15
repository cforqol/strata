// SPDX-License-Identifier: AGPL-3.0-or-later

package licensing

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const spdx = "SPDX-License-Identifier: AGPL-3.0-or-later"

// TestEverySourceHasSPDXHeader fails on any source file missing the header.
func TestEverySourceHasSPDXHeader(t *testing.T) {
	root := filepath.Join(filepath.Dir(filepath.Dir(mustWd(t))))
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".serena", "bin", "dist":
				return fs.SkipDir
			}
			return nil
		}
		n := d.Name()
		if !strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, ".sh") && !strings.HasSuffix(n, ".yml") &&
			!strings.HasSuffix(n, ".yaml") && n != "Makefile" && n != "Dockerfile" {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		head := string(b)
		if len(head) > 400 {
			head = head[:400]
		}
		if !strings.Contains(head, spdx) {
			t.Errorf("%s: missing %q", p, spdx)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func mustWd(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return wd
}
