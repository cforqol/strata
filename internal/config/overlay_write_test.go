// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestOverlayRoundTripBackupAndRemoval(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "overlay.toml")
	if o, err := ReadOverlay(p); err != nil || len(o.Jobs) != 0 {
		t.Fatalf("missing overlay must be empty: %v", err)
	}
	if err := EditOverlay(p, func(o *Overlay) error {
		j := o.Job("home", true)
		j.Include = append(j.Include, "/a")
		o.Job("empty", true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), "plain") && !strings.Contains(string(b), "Plain") || !strings.Contains(string(b), `include = ['/a']`) && !strings.Contains(string(b), `include = ["/a"]`) {
		t.Fatalf("overlay not plain toml:\n%s", b)
	}
	if strings.Contains(string(b), "empty") {
		t.Fatalf("empty job must be pruned:\n%s", b)
	}
	if _, err := os.Stat(p + ".bak"); err == nil {
		t.Fatal("no backup expected on first write")
	}
	if err := EditOverlay(p, func(o *Overlay) error {
		o.Job("home", false).Include = append(o.Job("home", false).Include, "/b")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	bak, err := os.ReadFile(p + ".bak")
	if err != nil || string(bak) != string(b) {
		t.Fatalf("backup must hold the previous version: %v", err)
	}
	// No change: no rewrite, backup untouched.
	if err := EditOverlay(p, func(*Overlay) error { return nil }); err != nil {
		t.Fatal(err)
	}
	// Emptying removes the file.
	if err := EditOverlay(p, func(o *Overlay) error { o.Jobs = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("empty overlay should remove the file: %v", err)
	}
	if left, _ := filepath.Glob(p + ".tmp-*"); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}

func TestOverlayInvalidIsNeverReplaced(t *testing.T) {
	p := filepath.Join(t.TempDir(), "overlay.toml")
	if err := os.WriteFile(p, []byte("[[job]]\ninclude = [\"/x\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	called := false
	if err := EditOverlay(p, func(*Overlay) error { called = true; return nil }); err == nil || called {
		t.Fatalf("an invalid overlay must stop the edit: %v", err)
	}
	if err := os.WriteFile(p, []byte("garbage ["), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadOverlay(p); err == nil {
		t.Fatal("syntax error expected")
	}
	if b, _ := os.ReadFile(p); string(b) != "garbage [" {
		t.Fatal("file must be untouched")
	}
}

func TestOverlayConcurrentEditsLoseNothing(t *testing.T) {
	p := filepath.Join(t.TempDir(), "overlay.toml")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = EditOverlay(p, func(o *Overlay) error {
				j := o.Job("home", true)
				j.Include = append(j.Include, "/p"+string(rune('a'+i)))
				return nil
			})
		}()
	}
	wg.Wait()
	o, err := ReadOverlay(p)
	if err != nil || len(o.Job("home", false).Include) != 8 {
		t.Fatalf("lost edits: %v %+v", err, o)
	}
}

func TestOverlayWriteErrors(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteOverlay(filepath.Join(blocker, "x", "overlay.toml"), &Overlay{}); err == nil {
		t.Fatal("unwritable directory must fail")
	}
	if err := EditOverlay(filepath.Join(blocker, "x", "overlay.toml"), func(*Overlay) error { return nil }); err == nil {
		t.Fatal("unwritable directory must fail")
	}
}

func TestNormalizePath(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"~/x/", "/h/x"}, {"rel/../y", "/cwd/y"}, {"/a/./b", "/a/b"}, {"~", "/h"},
	} {
		if got, err := NormalizePath(c.in, "/h", "/cwd"); err != nil || got != c.want {
			t.Errorf("%q: %q %v", c.in, got, err)
		}
	}
	for _, bad := range []string{"", "a\x00b", "~bob/x"} {
		if _, err := NormalizePath(bad, "/h", "/cwd"); err == nil {
			t.Errorf("%q must fail", bad)
		}
	}
}

func TestMergeTracksOverlayPaths(t *testing.T) {
	env := testEnv(t)
	path := filepath.Join(env.Home, "config.toml")
	if err := os.WriteFile(path, []byte(full), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EditOverlay(env.OverlayPath(), func(o *Overlay) error {
		o.Job("home", true).Include = []string{"/etc", "/new"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path, env)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Jobs[0].OverlayPaths; len(got) != 1 || got[0] != "/new" {
		t.Fatalf("only genuinely new paths are overlay paths: %v", got)
	}
}
