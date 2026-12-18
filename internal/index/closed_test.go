// SPDX-License-Identifier: AGPL-3.0-or-later

package index

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/cforqol/strata/internal/core"
)

// Every operation on a closed store reports an error instead of panicking or
// pretending to succeed: the index is disposable, the callers fall back to the repository.
func TestClosedStoreReportsErrors(t *testing.T) {
	ctx := context.Background()
	s := openStore(t)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	snaps := []core.Snapshot{{Name: "a"}}
	checks := map[string]func() error{
		"Bind":      func() error { _, err := s.Bind(ctx, "fp"); return err },
		"Rebuild":   func() error { return s.Rebuild(ctx) },
		"Indexed":   func() error { _, err := s.Indexed(ctx); return err },
		"Scrub":     func() error { return s.Scrub(ctx) },
		"Drift":     func() error { _, err := s.Drift(ctx, snaps); return err },
		"Sync":      func() error { _, err := s.Sync(ctx, snaps); return err },
		"Resolve":   func() error { _, err := s.Resolve(ctx, "a", "x"); return err },
		"Children":  func() error { _, err := s.Children(ctx, "a", "x"); return err },
		"Subtree":   func() error { _, err := s.Subtree(ctx, "a", "x", 1); return err },
		"Versions":  func() error { _, err := s.Versions(ctx, "x", snaps); return err },
		"Sample":    func() error { _, err := s.Sample(ctx, "a", 1, 1); return err },
		"Search":    func() error { _, err := s.Search(ctx, Query{Text: "x"}, snaps); return err },
		"History":   func() error { _, err := s.History(ctx, "x", snaps); return err },
		"reset":     func() error { return s.reset(ctx, "", false) },
		"dropIncom": func() error { return s.dropIncomplete() },
	}
	for name, fn := range checks {
		if err := fn(); err == nil {
			t.Errorf("%s on a closed store returned nil", name)
		}
	}
	if s.Complete(ctx, "a") {
		t.Error("Complete on a closed store must be false")
	}
}

func TestOpenFailsInUnusableDirectories(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(filepath.Join(file, "sub", "i.sqlite"), nil); err == nil {
		_ = s.Close()
		t.Fatal("a file in place of the directory must fail")
	}
	ro := filepath.Join(dir, "ro")
	if err := os.Mkdir(ro, 0o500); err != nil { // #nosec G301 -- test fixture
		t.Fatal(err)
	}
	if os.Getuid() != 0 {
		if s, err := Open(filepath.Join(ro, "i.sqlite"), nil); err == nil {
			_ = s.Close()
			t.Fatal("a read-only directory must fail")
		}
	}
}
