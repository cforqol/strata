// SPDX-License-Identifier: AGPL-3.0-or-later

// Package borgtest builds small throwaway Borg repositories for tests.
//
// It is a test helper: it is skipped with a clear message when borg is
// missing, unless STRATA_REQUIRE_BORG=1 (set in CI), in which case a missing
// borg fails the test. Repositories are unencrypted and live in t.TempDir();
// Borg's config/cache directories are redirected there so the user's real
// ones are never touched.
package borgtest

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// RequireEnv makes a missing borg binary a failure instead of a skip.
const RequireEnv = "STRATA_REQUIRE_BORG"

// Fixture is a throwaway repository plus the environment needed to use it.
type Fixture struct {
	Bin  string   // absolute path of the borg binary
	Repo string   // repository path
	Env  []string // environment for borg invocations (appended to os.Environ)

	Passphrase string // empty for unencrypted repositories
	t          testing.TB
}

// Look returns the borg binary path or "" when it is unavailable.
func Look() string {
	p, err := exec.LookPath("borg")
	if err != nil {
		return ""
	}
	return p
}

// Skip is the shared skip/fail decision for a missing binary.
func skipOrFail(t testing.TB, bin string, required bool) bool {
	t.Helper()
	if bin != "" {
		return false
	}
	if required {
		t.Fatalf("borg not found but %s=1: install borgbackup", RequireEnv)
		return true
	}
	t.Skip("borg not installed; skipping integration test (set " + RequireEnv + "=1 to require it)")
	return true
}

// New creates an empty unencrypted repository.
func New(t testing.TB) *Fixture {
	t.Helper()
	return build(t, t.TempDir(), "")
}

func build(t testing.TB, base, passphrase string) *Fixture {
	t.Helper()
	bin := Look()
	if skipOrFail(t, bin, os.Getenv(RequireEnv) == "1") {
		return nil
	}
	f := &Fixture{Bin: bin, Repo: filepath.Join(base, "repo"), Passphrase: passphrase, t: t}
	f.Env = []string{
		"BORG_BASE_DIR=" + filepath.Join(base, "borg"),
		"BORG_UNKNOWN_UNENCRYPTED_REPO_ACCESS_IS_OK=yes",
		"BORG_RELOCATED_REPO_ACCESS_IS_OK=yes",
		"BORG_HOSTNAME_IS_UNIQUE=yes",
		"TZ=UTC", // deterministic timestamps in borg's human output
	}
	if passphrase == "" {
		f.Run("init", "--encryption=none", f.Repo)
	} else {
		// Test-only: the fixture, not strata, uses a plain env passphrase.
		f.Env = append(f.Env, "BORG_PASSPHRASE="+passphrase)
		f.Run("init", "--encryption=repokey", f.Repo)
	}
	return f
}

var (
	mu     sync.Mutex
	shared = map[string]*Fixture{}
	dirs   []string
)

// EncryptedPassphrase is the passphrase of the SharedEncrypted repository.
const EncryptedPassphrase = "correct horse battery staple"

// Shared returns a process-wide read-only repository holding the Standard
// snapshots. Borg costs about a second per call, so tests that only read
// share one. Call Cleanup from TestMain.
func Shared(t testing.TB) *Fixture { return sharedFixture(t, "plain", "") }

// SharedEncrypted is Shared with an encrypted repository (EncryptedPassphrase).
func SharedEncrypted(t testing.TB) *Fixture {
	return sharedFixture(t, "enc", EncryptedPassphrase)
}

func sharedFixture(t testing.TB, key, pass string) *Fixture {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	if f, ok := shared[key]; ok {
		c := *f
		c.t = t
		return &c
	}
	if Look() == "" {
		skipOrFail(t, "", os.Getenv(RequireEnv) == "1")
		return nil
	}
	base, err := os.MkdirTemp("", "strata-borgtest-")
	if err != nil {
		t.Fatal(err)
	}
	dirs = append(dirs, base)
	f := build(t, base, pass)
	f.Standard()
	shared[key] = f
	c := *f
	c.t = t
	return &c
}

// Cleanup removes shared repositories; call it from TestMain.
func Cleanup() {
	mu.Lock()
	defer mu.Unlock()
	for _, d := range dirs {
		_ = os.RemoveAll(d)
	}
	dirs, shared = nil, map[string]*Fixture{}
}

// Run executes borg with argv (never a shell) and fails the test on error.
func (f *Fixture) Run(args ...string) string {
	f.t.Helper()
	out, err := f.run(context.Background(), "", args...)
	if err != nil {
		f.t.Fatalf("borg %v: %v\n%s", args, err, out)
	}
	return out
}

func (f *Fixture) run(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, f.Bin, args...) // #nosec G204 -- test helper, argv only
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), f.Env...)
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	return buf.String(), err
}

// Archive creates a snapshot called name at time ts containing files
// (relative path -> content). A nil content value creates a directory.
// Names may contain spaces, quotes, dollar signs, backticks or newlines.
func (f *Fixture) Archive(name string, ts time.Time, files map[string]string) {
	f.t.Helper()
	src := f.t.TempDir()
	for rel, body := range files {
		p := filepath.Join(src, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			f.t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			f.t.Fatal(err)
		}
	}
	out, err := f.run(context.Background(), src, "create", "--timestamp", ts.UTC().Format("2006-01-02T15:04:05"),
		f.Repo+"::"+name, ".")
	if err != nil {
		f.t.Fatalf("borg create: %v\n%s", err, out)
	}
}

// Standard creates two snapshots exercising the awkward-filename cases of plan 20.
// It returns the snapshot names, oldest first.
func (f *Fixture) Standard() []string {
	f.t.Helper()
	base := time.Date(2024, 11, 20, 12, 0, 0, 0, time.UTC)
	f.Archive("snap-1", base, map[string]string{
		"docs/readme.txt":       "hello",
		"docs/with space.txt":   "space",
		"docs/quote'single.txt": "q1",
		"docs/dollar$HOME.txt":  "d",
		"docs/back`tick`.txt":   "b",
		"docs/new\nline.txt":    "n",
		"docs/old-only.txt":     "gone later",
		"pat[a]*/x?.txt":        "glob chars",
		"docs/re:literal.txt":   "style prefix",
		"big/data.bin":          "0123456789",
	})
	f.Archive("snap-2", base.Add(24*time.Hour), map[string]string{
		"docs/readme.txt":     "hello v2",
		"docs/with space.txt": "space",
		"big/data.bin":        "0123456789",
	})
	return []string{"snap-1", "snap-2"}
}
