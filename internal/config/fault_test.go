// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteAtomicFailures(t *testing.T) {
	d := t.TempDir()
	target := filepath.Join(d, "overlay.toml")
	if err := os.MkdirAll(filepath.Join(target, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(target, []byte("a")); err == nil {
		t.Fatal("rename onto a directory must fail")
	}
	if es, _ := filepath.Glob(filepath.Join(d, "overlay.toml.tmp-*")); len(es) != 0 {
		t.Fatalf("temp files left: %v", es)
	}
	if err := writeAtomic(filepath.Join(d, "missing", "o.toml"), []byte("a")); err == nil {
		t.Fatal("missing directory must fail")
	}
}
