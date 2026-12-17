// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveTreeHandlesReadOnlyFolders(t *testing.T) {
	root := filepath.Join(t.TempDir(), "copy-x")
	sub := filepath.Join(root, "ro")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "f"), []byte("x"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sub, 0o500); err != nil {
		t.Fatal(err)
	}
	removeTree(root)
	if _, err := os.Stat(root); err == nil {
		t.Fatal("copy survived")
	}
}
