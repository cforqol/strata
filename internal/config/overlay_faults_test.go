// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteAtomicFaults(t *testing.T) {
	dir := t.TempDir()
	// The directory does not exist: no temporary file can be created.
	if err := writeAtomic(filepath.Join(dir, "missing", "f"), []byte("x")); err == nil {
		t.Error("missing directory must fail")
	}
	// The target is a directory: the final rename fails and nothing is left behind.
	target := filepath.Join(dir, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "keep"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(target, []byte("x")); err == nil {
		t.Error("renaming over a directory must fail")
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "target.tmp-*")); len(left) != 0 {
		t.Errorf("temporary files left behind: %v", left)
	}
	if err := syncDir(filepath.Join(dir, "missing")); err == nil {
		t.Error("syncing a missing directory must fail")
	}
}

func TestWriteOverlayFaults(t *testing.T) {
	dir := t.TempDir()
	o := &Overlay{Jobs: []OverlayJob{{Name: "home", Include: []string{"/a"}}}}

	// The previous version cannot be kept: nothing is replaced.
	p := filepath.Join(dir, "a", "overlay.toml")
	if err := WriteOverlay(p, o); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p+".bak", 0o700); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(p)
	o2 := &Overlay{Jobs: []OverlayJob{{Name: "home", Include: []string{"/b"}}}}
	if err := WriteOverlay(p, o2); err == nil || !strings.Contains(err.Error(), "previous") {
		t.Errorf("a failed backup must stop the write: %v", err)
	}
	if after, _ := os.ReadFile(p); string(after) != string(before) {
		t.Error("the overlay changed although its backup failed")
	}

	// The overlay path is a directory: it cannot be read, so it is not replaced.
	d := filepath.Join(dir, "b", "overlay.toml")
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := WriteOverlay(d, o); err == nil || !strings.Contains(err.Error(), "cannot read overlay") {
		t.Errorf("%v", err)
	}
	if _, err := ReadOverlay(d); err == nil {
		t.Error("a directory is not an overlay")
	}

	// Removing the file of an emptied overlay fails when it cannot be removed.
	ro := filepath.Join(dir, "c")
	if err := os.MkdirAll(ro, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(ro, "overlay.toml")
	if err := WriteOverlay(file, o); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ro, 0o500); err != nil { // #nosec G302 -- deliberate fault injection
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(ro, 0o700) }() // #nosec G302 -- restore for cleanup
	if os.Geteuid() != 0 {
		if err := WriteOverlay(file, &Overlay{}); err == nil {
			t.Error("removal in a read-only directory must fail")
		}
		if err := WriteOverlay(file, o2); err == nil {
			t.Error("writing in a read-only directory must fail")
		}
	}
}

func TestEditOverlayFaults(t *testing.T) {
	dir := t.TempDir()
	// Lock file cannot be created.
	if err := os.WriteFile(filepath.Join(dir, "blocker"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := lockFile(filepath.Join(dir, "blocker", "x.lock")); err == nil {
		t.Error("lock under a file must fail")
	}
	// A failing callback stores nothing.
	p := filepath.Join(dir, "overlay.toml")
	if err := EditOverlay(p, func(o *Overlay) error {
		o.Job("home", true).Include = []string{"/a"}
		return os.ErrInvalid
	}); err == nil {
		t.Fatal("callback error must surface")
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Error("a failed edit must not write")
	}
	// A huge overlay is refused rather than read.
	if err := os.WriteFile(p, make([]byte, maxFileSize+10), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EditOverlay(p, func(*Overlay) error { return nil }); err == nil {
		t.Error("an oversized overlay must be refused")
	}
}
