// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/borgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	borgtest.Cleanup()
	os.Exit(code)
}

func clientFor(t *testing.T, fx *borgtest.Fixture, mod func(*Config)) *Client {
	t.Helper()
	var env []string
	for _, kv := range fx.Env {
		if !strings.HasPrefix(kv, "BORG_PASSPHRASE=") { // strata never takes it from the environment
			env = append(env, kv)
		}
	}
	cfg := Config{Bin: fx.Bin, Repo: fx.Repo, Env: env}
	if mod != nil {
		mod(&cfg)
	}
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func walk(t *testing.T, c *Client, archive, prefix string) map[string]Entry {
	t.Helper()
	got := map[string]Entry{}
	err := c.WalkEntries(context.Background(), archive, prefix, func(e Entry) error { got[e.Path] = e; return nil })
	if err != nil {
		t.Fatalf("walk %q %q: %v", archive, prefix, err)
	}
	return got
}

func TestIntegrationListAndVersion(t *testing.T) {
	t.Parallel()
	fx := borgtest.Shared(t)
	c := clientFor(t, fx, nil)
	v, err := c.Version(context.Background())
	if err != nil || !strings.HasPrefix(v, "1.") {
		t.Fatalf("version %q %v", v, err)
	}
	l, err := c.ListArchives(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if l.Repo.ID == "" || l.Repo.Encryption != "none" || len(l.Archives) != 2 {
		t.Fatalf("listing %+v", l)
	}
	names := []string{l.Archives[0].Name, l.Archives[1].Name}
	sort.Strings(names)
	if names[0] != "snap-1" || names[1] != "snap-2" {
		t.Fatalf("names %v", names)
	}
	for _, a := range l.Archives {
		want := time.Date(2024, 11, 20, 12, 0, 0, 0, time.UTC)
		if a.Name == "snap-2" {
			want = want.Add(24 * time.Hour)
		}
		if !a.Time.Equal(want) {
			t.Errorf("%s time %v want %v", a.Name, a.Time, want)
		}
	}
}

func TestIntegrationHostileFilenamesRoundTrip(t *testing.T) {
	t.Parallel()
	c := clientFor(t, borgtest.Shared(t), nil)
	all := walk(t, c, "snap-1", "")
	for _, p := range []string{
		"docs/readme.txt", "docs/with space.txt", "docs/quote'single.txt", "docs/dollar$HOME.txt",
		"docs/back`tick`.txt", "docs/new\nline.txt", "pat[a]*/x?.txt", "docs/re:literal.txt", "big/data.bin",
	} {
		e, ok := all[p]
		if !ok || e.Type != NodeFile {
			t.Errorf("%q missing or not a file (have %d entries)", p, len(all))
		}
	}
	if r, ok := all[""]; !ok || r.Type != NodeDir {
		t.Errorf("root entry missing: %+v", r)
	}
	// Each hostile prefix selects exactly itself, never a glob or pattern-style expansion.
	for prefix, want := range map[string][]string{
		"pat[a]*":              {"pat[a]*", "pat[a]*/x?.txt"},
		"docs/re:literal.txt":  {"docs/re:literal.txt"},
		"docs/new\nline.txt":   {"docs/new\nline.txt"},
		"docs/with space.txt":  {"docs/with space.txt"},
		"docs/dollar$HOME.txt": {"docs/dollar$HOME.txt"},
		"docs/back`tick`.txt":  {"docs/back`tick`.txt"},
	} {
		t.Run(strings.ReplaceAll(prefix, "\n", "NL"), func(t *testing.T) {
			t.Parallel()
			got := walk(t, c, "snap-1", prefix)
			var keys []string
			for k := range got {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			if strings.Join(keys, "|") != strings.Join(want, "|") {
				t.Errorf("prefix %q: got %q want %q", prefix, keys, want)
			}
		})
	}
	// Prefix matches on directory boundaries only ("doc" must not match "docs/...").
	if got := walk(t, c, "snap-1", "doc"); len(got) != 0 {
		t.Errorf("partial component matched: %v", got)
	}
}

func TestIntegrationErrors(t *testing.T) {
	t.Parallel()
	fx := borgtest.Shared(t)
	ctx := context.Background()

	missing := clientFor(t, fx, func(c *Config) { c.Repo = filepath.Join(t.TempDir(), "nope") })
	if _, err := missing.ListArchives(ctx); !errors.Is(err, KindNotFound) {
		t.Errorf("missing repo: %v", err)
	}
	c := clientFor(t, fx, nil)
	err := c.WalkEntries(ctx, "no-such-archive", "", func(Entry) error { return nil })
	if !errors.Is(err, KindNotFound) {
		t.Errorf("missing archive: %v", err)
	}
	nb := clientFor(t, fx, func(c *Config) { c.Bin = filepath.Join(t.TempDir(), "no-borg") })
	if _, err := nb.ListArchives(ctx); !errors.Is(err, KindNotInstalled) {
		t.Errorf("no binary: %v", err)
	}
	slow := clientFor(t, fx, func(c *Config) { c.OpTimeout = time.Millisecond })
	if _, err := slow.ListArchives(ctx); !errors.Is(err, KindTimeout) {
		t.Errorf("timeout: %v", err)
	}
}

func TestIntegrationEncryptedRepository(t *testing.T) {
	t.Parallel()
	fx := borgtest.SharedEncrypted(t)
	ctx := context.Background()
	dir := t.TempDir()
	good, bad := filepath.Join(dir, "good"), filepath.Join(dir, "bad")
	if err := os.WriteFile(good, []byte(borgtest.EncryptedPassphrase+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bad, []byte("wrong\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := clientFor(t, fx, nil).ListArchives(ctx); !errors.Is(err, KindAuth) {
		t.Errorf("no passphrase must be auth error: %v", err)
	}
	if _, err := clientFor(t, fx, func(c *Config) { c.Passphrase = Passphrase{File: bad} }).ListArchives(ctx); !errors.Is(err, KindAuth) {
		t.Errorf("wrong passphrase must be auth error: %v", err)
	}
	for name, src := range map[string]Passphrase{
		"file":    {File: good},
		"command": {Command: []string{"cat", good}},
	} {
		c := clientFor(t, fx, func(c *Config) { c.Passphrase = src })
		l, err := c.ListArchives(ctx)
		if err != nil || len(l.Archives) != 2 || l.Repo.Encryption != "repokey" {
			t.Errorf("%s: %+v %v", name, l, err)
		}
		if got := walk(t, c, "snap-1", "docs/with space.txt"); len(got) != 1 {
			t.Errorf("%s: walk %v", name, got)
		}
	}
}
