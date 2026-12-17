// SPDX-License-Identifier: AGPL-3.0-or-later

package index

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRestrictSkipsSymlinksAndMissingFiles(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o640); err != nil { // #nosec G302 -- test fixture
		t.Fatal(err)
	}
	path := filepath.Join(dir, "i.sqlite")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	restrict(path) // must not chmod through the link, nor fail on missing -wal and -shm
	if st, _ := os.Stat(target); st.Mode().Perm() != 0o640 {
		t.Fatalf("chmod followed a symlink: %v", st.Mode().Perm())
	}
}
