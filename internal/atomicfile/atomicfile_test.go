// SPDX-License-Identifier: AGPL-3.0-or-later

package atomicfile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteReplacesAtomicallyWithMode(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f")
	for _, body := range []string{"one", "two"} {
		if err := Write(p, []byte(body), 0o640, ".f-"); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(p); string(b) != body {
			t.Fatalf("%q", b)
		}
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v", st.Mode().Perm())
	}
}

func TestWriteFailuresLeaveNothingBehind(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "t")
	if err := os.MkdirAll(filepath.Join(target, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := Write(target, []byte("a"), 0o600, ".t-"); err == nil {
		t.Fatal("rename onto a directory must fail")
	}
	if es, _ := filepath.Glob(filepath.Join(dir, ".t-*")); len(es) != 0 {
		t.Fatalf("temp files left: %v", es)
	}
	if err := Write(filepath.Join(dir, "missing", "f"), nil, 0o600, ".m-"); err == nil {
		t.Fatal("missing directory must fail")
	}
}
