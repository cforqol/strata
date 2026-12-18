// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cforqol/strata/internal/core"
)

// raceBackend restores a file into the temporary folder and, while it "runs",
// lets a hook create something at the final path.
type raceBackend struct {
	*fakeBackend
	during func()
}

func (r *raceBackend) Restore(_ context.Context, _, _, dest string) (bool, error) {
	if r.during != nil {
		r.during()
	}
	return false, os.WriteFile(filepath.Join(dest, "a.txt"), []byte("restored"), 0o600)
}

// A file that appears at the destination while borg extracts must survive:
// the restore refuses instead of replacing it.
func TestRestoreNeverReplacesAFileCreatedDuringExtraction(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	final := filepath.Join(dir, "a.txt")
	b := &raceBackend{fakeBackend: &fakeBackend{}, during: func() {
		if err := os.WriteFile(final, []byte("precious"), 0o600); err != nil {
			t.Error(err)
		}
	}}
	app := &App{}
	_, err := app.restoreInto(context.Background(), b, core.Snapshot{Name: "s"}, core.Node{Name: "a.txt", Path: "a.txt"}, final)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("want an already-exists refusal, got %v", err)
	}
	if got, _ := os.ReadFile(final); string(got) != "precious" {
		t.Fatalf("existing file was replaced: %q", got)
	}
	if es, _ := os.ReadDir(dir); len(es) != 1 {
		t.Errorf("temporary restore folder left behind: %v", es)
	}
}

func TestRestoreIntoFreePathAndExistingDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	app := &App{}
	b := &raceBackend{fakeBackend: &fakeBackend{}}
	final := filepath.Join(dir, "a.txt")
	if _, err := app.restoreInto(context.Background(), b, core.Snapshot{Name: "s"}, core.Node{Name: "a.txt", Path: "a.txt"}, final); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(final); string(got) != "restored" {
		t.Fatalf("%q", got)
	}
	// An empty directory at the target is also not replaced.
	empty := filepath.Join(dir, "d")
	b.during = func() { _ = os.Mkdir(empty, 0o700) }
	if _, err := app.restoreInto(context.Background(), b, core.Snapshot{Name: "s"}, core.Node{Name: "a.txt", Path: "a.txt"}, empty); err == nil {
		t.Fatal("an empty directory created during extraction must also be kept")
	}
}

func TestRenameNoReplaceFallback(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "s"), filepath.Join(dir, "d")
	if err := os.WriteFile(src, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := renameNoReplaceFallback(src, dst); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := renameNoReplaceFallback(src, dst); !os.IsExist(err) {
		t.Fatalf("fallback must refuse an existing target, got %v", err)
	}
}

// Names come from snapshots; an escape sequence in one must not reach the terminal through an error.
func TestErrorsNeverCarryEscapeSequences(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	name := "a\x1b[2Jb\u202e.txt"
	final := filepath.Join(dir, name)
	if err := os.WriteFile(final, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newHarness(map[string]string{})
	app := h.app
	_, err := app.restoreInto(context.Background(), &raceBackend{fakeBackend: &fakeBackend{}}, core.Snapshot{Name: "s"}, core.Node{Name: name, Path: name}, final)
	if err == nil {
		t.Fatal("must refuse an existing target")
	}
	app.fail(err)
	if out := h.err.String(); strings.ContainsAny(out, "\x1b\u202e") || !strings.Contains(out, "already exists") {
		t.Fatalf("%q", out)
	}
	if got := sanitizeText("a\nb\tc\x1b[0m"); got != "a\nb\tc?[0m" {
		t.Fatalf("%q", got)
	}
}

func TestRestoreWarnsWhenNoReplaceIsUnavailable(t *testing.T) {
	old := moveIntoPlace
	defer func() { moveIntoPlace = old }()
	moveIntoPlace = func(src, dst string) (bool, error) { return true, renameNoReplaceFallback(src, dst) }
	h := newHarness(map[string]string{})
	final := filepath.Join(t.TempDir(), "a.txt")
	b := &raceBackend{fakeBackend: &fakeBackend{}}
	if _, err := h.app.restoreInto(context.Background(), b, core.Snapshot{Name: "s"}, core.Node{Name: "a.txt", Path: "a.txt"}, final); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.err.String(), "best effort") {
		t.Fatalf("no warning: %q", h.err.String())
	}
}
