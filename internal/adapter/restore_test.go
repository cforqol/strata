// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/borgtest"
)

func TestExtractToValidationAndArgv(t *testing.T) {
	fe := &fakeExec{next: canned("", 1, "warn")}
	c := newTestClient(t, fe, nil)
	dest := t.TempDir()
	warn, err := c.ExtractTo(context.Background(), "snap", "/a/b/it's `x`", dest)
	if err != nil || !warn {
		t.Fatalf("warn=%v err=%v", warn, err)
	}
	want := []string{"borg", "--log-json", "extract", "--lock-wait", "1", "--strip-components", "2", "--", "/repo::snap", "pp:a/b/it's `x`"}
	if strings.Join(fe.calls[0].Argv, "\x00") != strings.Join(want, "\x00") || fe.calls[0].Dir != dest {
		t.Fatalf("argv %q dir %q", fe.calls[0].Argv, fe.calls[0].Dir)
	}
	// Top-level path: nothing to strip.
	fe = &fakeExec{next: canned("", 0, "")}
	c = newTestClient(t, fe, nil)
	if warn, err := c.ExtractTo(context.Background(), "snap", "top", dest); err != nil || warn {
		t.Fatalf("%v %v", warn, err)
	}
	if strings.Contains(strings.Join(fe.calls[0].Argv, " "), "strip") {
		t.Fatalf("argv %q", fe.calls[0].Argv)
	}
	file := filepath.Join(dest, "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, a := range map[string][3]string{
		"empty archive": {"", "p", dest}, "empty path": {"s", "/", dest}, "nul": {"s\x00", "p", dest},
		"missing dest": {"s", "p", filepath.Join(dest, "nope")}, "file dest": {"s", "p", file},
	} {
		if _, err := c.ExtractTo(context.Background(), a[0], a[1], a[2]); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	fe = &fakeExec{next: canned("", 2, `{"type":"log_message","levelname":"ERROR","message":"x","msgid":"IntegrityError"}`)}
	if _, err := newTestClient(t, fe, nil).ExtractTo(context.Background(), "s", "p", dest); !errors.Is(err, KindCorruption) {
		t.Fatalf("%v", err)
	}
	fe = &fakeExec{next: func(int, context.Context, Cmd) (Process, error) { return nil, errors.New("fork") }}
	if _, err := newTestClient(t, fe, nil).ExtractTo(context.Background(), "s", "p", dest); err == nil {
		t.Fatal("start failure swallowed")
	}
}

func TestNewClientMakesLocalRepoAbsolute(t *testing.T) {
	c, err := NewClient(Config{Repo: "relative/repo"})
	if err != nil || !filepath.IsAbs(c.cfg.Repo) || !strings.HasSuffix(c.cfg.Repo, "relative/repo") {
		t.Fatalf("%q %v", c.cfg.Repo, err)
	}
	c, _ = NewClient(Config{Repo: "user@host:repo"})
	if c.cfg.Repo != "user@host:repo" {
		t.Fatalf("remote repo rewritten: %q", c.cfg.Repo)
	}
}

func TestIntegrationExtractToDirectoryAndFile(t *testing.T) {
	t.Parallel()
	fx := borgtest.New(t)
	src := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	root := filepath.Join(src, "data")
	must(os.MkdirAll(filepath.Join(root, "sub dir"), 0o750))
	must(os.WriteFile(filepath.Join(root, "a.txt"), []byte("A"), 0o640))
	must(os.WriteFile(filepath.Join(root, "sub dir", "it's `x`\n$y.txt"), []byte("hostile"), 0o600))
	must(os.Symlink("a.txt", filepath.Join(root, "link")))
	must(os.Link(filepath.Join(root, "a.txt"), filepath.Join(root, "hard")))
	c := clientFor(t, fx, nil)
	if _, err := c.Create(context.Background(), "s", []string{root}, CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	prefix := strings.TrimPrefix(root, "/")

	dest := t.TempDir()
	warn, err := c.ExtractTo(context.Background(), "s", prefix, dest)
	if err != nil || warn {
		t.Fatalf("dir restore: %v %v", warn, err)
	}
	for name, want := range map[string]string{"data/a.txt": "A", "data/sub dir/it's `x`\n$y.txt": "hostile", "data/hard": "A"} {
		b, err := os.ReadFile(filepath.Join(dest, name))
		if err != nil || string(b) != want {
			t.Errorf("%q: %q %v", name, b, err)
		}
	}
	if l, err := os.Readlink(filepath.Join(dest, "data", "link")); err != nil || l != "a.txt" {
		t.Errorf("symlink: %q %v", l, err)
	}
	if st, _ := os.Stat(filepath.Join(dest, "data", "a.txt")); st.Mode().Perm() != 0o640 {
		t.Errorf("mode not preserved: %v", st.Mode())
	}

	one := t.TempDir()
	if _, err := c.ExtractTo(context.Background(), "s", prefix+"/sub dir/it's `x`\n$y.txt", one); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(one, "it's `x`\n$y.txt")); err != nil || string(b) != "hostile" {
		t.Errorf("single file: %q %v", b, err)
	}
	// A hardlinked file restored on its own (its link partner is not extracted).
	solo := t.TempDir()
	if _, err := c.ExtractTo(context.Background(), "s", prefix+"/hard", solo); err != nil {
		t.Fatalf("hardlink alone: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(solo, "hard")); err != nil || string(b) != "A" {
		t.Errorf("hardlink alone: %q %v", b, err)
	}
	// A relative repository path keeps working although borg runs in another directory.
	rel, err := filepath.Rel(mustGetwd(t), fx.Repo)
	if err != nil {
		t.Skip("no relative path to the repository")
	}
	rc, err := NewClient(Config{Bin: fx.Bin, Repo: rel, Env: fx.Env})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rc.ExtractTo(context.Background(), "s", prefix+"/a.txt", t.TempDir()); err != nil {
		t.Fatalf("relative repo: %v", err)
	}
	_ = time.Now
}

func mustGetwd(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return wd
}
