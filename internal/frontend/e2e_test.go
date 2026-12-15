// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/borgtest"
	"github.com/cforqol/strata/internal/core"
)

// End to end with real borg: browse, teach, restore a folder and a file.
func TestIntegrationBrowseAndRestore(t *testing.T) {
	t.Parallel()
	fx := borgtest.New(t)
	base := t.TempDir()
	src := filepath.Join(base, "src")
	dir := filepath.Join(src, "my docs")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	hostile := "it's `x` $y\nz.txt"
	for name, body := range map[string]string{"a.txt": "A", hostile: "hostile", "gone.txt": "soon removed"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h := newHarness(map[string]string{"STRATA_REPO": fx.Repo})
	h.app.Now = time.Now
	h.app.Open = func(s Settings, log *slog.Logger) (Backend, error) {
		cl, err := adapter.NewClient(adapter.Config{Bin: fx.Bin, Repo: s.Repo, Env: fx.Env, Logger: log})
		if err != nil {
			return nil, err
		}
		return borgBackend{Direct: core.NewDirect(cl, log), cl: cl}, nil
	}
	rel := strings.TrimPrefix(dir, "/")
	if code := h.run("run", "--name", "one", src); code != ExitOK {
		t.Fatalf("run one: %d %s", code, h.err.String())
	}
	time.Sleep(1100 * time.Millisecond) // borg timestamps have one-second resolution
	if err := os.Remove(filepath.Join(dir, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	if code := h.run("run", "--name", "two", src); code != ExitOK {
		t.Fatalf("run two: %d %s", code, h.err.String())
	}
	h.out.Reset()
	if code := h.run("ls", "-l", rel); code != ExitOK || !strings.Contains(h.out.String(), "a.txt") || !strings.Contains(h.out.String(), "snapshot two") {
		t.Fatalf("ls: %d\n%s%s", code, h.out.String(), h.err.String())
	}
	// A file removed in the newest snapshot teaches where it still exists.
	h.err.Reset()
	if code := h.run("cat", rel+"/gone.txt"); code != ExitNotFound ||
		!strings.Contains(h.err.String(), "It exists in 1 earlier snapshot:") || !strings.Contains(h.err.String(), "strata get -s @=one") {
		t.Fatalf("teach: %d\n%s", code, h.err.String())
	}
	dest := filepath.Join(base, "out")
	if err := os.Mkdir(dest, 0o750); err != nil {
		t.Fatal(err)
	}
	if code := h.run("get", rel, dest); code != ExitOK {
		t.Fatalf("get dir: %d %s", code, h.err.String())
	}
	for name, want := range map[string]string{"a.txt": "A", hostile: "hostile"} {
		if b, err := os.ReadFile(filepath.Join(dest, "my docs", name)); err != nil || string(b) != want {
			t.Errorf("%q: %q %v", name, b, err)
		}
	}
	if code := h.run("get", "-s", "one", rel+"/gone.txt", filepath.Join(dest, "recovered.txt")); code != ExitOK {
		t.Fatalf("get from older snapshot: %d %s", code, h.err.String())
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "recovered.txt")); string(b) != "soon removed" {
		t.Errorf("recovered %q", b)
	}
	h.out.Reset()
	if code := h.run("--json", "ls", "-t", rel); code != ExitOK {
		t.Fatalf("json tree: %d %s", code, h.err.String())
	}
	_ = mustJSON(t, h.out.String())
}

func TestXDGOpen(t *testing.T) {
	bin := t.TempDir()
	marker := filepath.Join(t.TempDir(), "marker")
	script := "#!/bin/sh\nprintf '%s' \"$1\" > " + marker + "\n"
	if err := os.WriteFile(filepath.Join(bin, "xdg-open"), []byte(script), 0o700); err != nil { // #nosec G306 -- test stub must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if err := xdgOpen(context.Background(), "some file"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(marker); err == nil && string(b) == "some file" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if b, _ := os.ReadFile(marker); string(b) != "some file" {
		t.Fatalf("handler not invoked with the path as one argument: %q", b)
	}
	t.Setenv("PATH", t.TempDir())
	if err := xdgOpen(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("%v", err)
	}
}

func TestRestoreAdapterDelegation(t *testing.T) {
	b, err := openBorg(Settings{Repo: t.TempDir()}, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Restore(context.Background(), "s", "p", t.TempDir()); err == nil {
		t.Fatal("restoring from a non-repository must fail")
	}
}
