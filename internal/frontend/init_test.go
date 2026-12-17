// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/borgtest"
	"github.com/cforqol/strata/internal/config"
)

func (f *fakeBackend) InitRepo(_ context.Context, mode string) error {
	f.initMode = mode
	return f.initErr
}

func (f *fakeBackend) ExportKey(_ context.Context, dest string) error {
	f.exportDest = dest
	return f.exportErr
}

func initHarness(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(nil)
	path := filepath.Join(t.TempDir(), "strata", "config.toml")
	h.app.ConfigPath = func() string { return path }
	return h, path
}

func TestInitWritesOnceAndPrintsRecoverySet(t *testing.T) {
	h, path := initHarness(t)
	code := h.run("init", "--host", "nas.lan", "--user", "borg", "--repo-path", "/srv/borg/laptop", "--protect", "docs dir", "--passphrase-file", "pw")
	if code != ExitOK {
		t.Fatalf("%d %s", code, h.err.String())
	}
	out := h.out.String()
	for _, want := range []string{"Wrote " + path, "KEEP THESE THREE THINGS", "1. The passphrase", "borg@nas.lan:/srv/borg/laptop", "3. The repository key export", "cannot be recovered"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	text, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(text), `host = "nas.lan"`) || !strings.Contains(string(text), "docs dir") {
		t.Fatalf("%v\n%s", err, text)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
	if _, err := config.Load(path, config.DefaultEnv()); err != nil {
		t.Errorf("written config does not load: %v", err)
	}
	// Second init never overwrites.
	h.err.Reset()
	if code := h.run("init", "--repo-path", "/other"); code != ExitConfig || !strings.Contains(h.err.String(), "never rewrites") {
		t.Fatalf("%d %q", code, h.err.String())
	}
	if again, _ := os.ReadFile(path); string(again) != string(text) {
		t.Fatal("config was rewritten")
	}
}

func TestInitValidationAndUsage(t *testing.T) {
	h, path := initHarness(t)
	if h.run("init") != ExitConfig || !strings.Contains(h.err.String(), "usage: strata init") {
		t.Fatalf("missing repo path: %q", h.err.String())
	}
	h.out.Reset()
	if h.run("init", "-h") != ExitOK || !strings.Contains(h.out.String(), "usage: strata init") {
		t.Fatalf("help: %q", h.out.String())
	}
	h.err.Reset()
	if code := h.run("init", "--host", "-oProxyCommand=x", "--user", "u", "--repo-path", "r"); code != ExitConfig || !strings.Contains(h.err.String(), "host") {
		t.Fatalf("%d %q", code, h.err.String())
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("an invalid config was written")
	}
	if h.run("init", "--repo-path", "/r", "extra") != ExitConfig {
		t.Error("stray argument accepted")
	}
	if h.run("init", "--bogus") != ExitConfig {
		t.Error("unknown flag accepted")
	}
	// A config path whose directory cannot be created.
	h.app.ConfigPath = func() string { return filepath.Join(path, "nested", "c.toml") }
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
		_ = os.WriteFile(path, []byte("x"), 0o600)
		if h.run("init", "--repo-path", "/r") != ExitConfig {
			t.Error("unwritable config path accepted")
		}
	}
}

func TestInitCreateRepoAndExportKey(t *testing.T) {
	h, _ := initHarness(t)
	key := filepath.Join(t.TempDir(), "key.txt")
	if code := h.run("init", "--repo-path", "/r", "--create-repo", "--encryption", "repokey", "--export-key", key); code != ExitOK {
		t.Fatalf("%d %s", code, h.err.String())
	}
	if h.be.initMode != "repokey" || h.be.exportDest != key {
		t.Fatalf("%+v", h.be)
	}
	if !strings.Contains(h.out.String(), "Exported the repository key") || !strings.Contains(h.out.String(), "stored on offline media") {
		t.Fatalf("%q", h.out.String())
	}
	// Failures map through classify and no config is left behind, so a retry works.
	h, path := initHarness(t)
	h.be.initErr = &adapter.Error{Kind: adapter.KindUnreachable, Op: "init"}
	if code := h.run("init", "--repo-path", "/r", "--create-repo"); code != ExitUnreachable {
		t.Fatalf("%d", code)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("no config may be written when repository creation fails")
	}
	h.be.initErr = nil
	if code := h.run("init", "--repo-path", "/r", "--create-repo"); code != ExitOK {
		t.Fatalf("retry after a failed creation: %d %s", code, h.err.String())
	}
	h, _ = initHarness(t)
	h.be.exportErr = &adapter.Error{Kind: adapter.KindAuth, Op: "key-export"}
	if code := h.run("init", "--repo-path", "/r", "--export-key", key); code != ExitRepo {
		t.Fatalf("%d", code)
	}
	h, _ = initHarness(t)
	h.app.Open = func(Settings, *slog.Logger) (Backend, error) { return nil, errors.New("no borg") }
	if code := h.run("init", "--repo-path", "/r", "--create-repo"); code != ExitRepo {
		t.Fatalf("open failure: %d", code)
	}
}

// End to end with real borg: init creates an encrypted repository and key
// export, then run, list and cat work from the written config alone.
func TestIntegrationInitThenUse(t *testing.T) {
	t.Parallel()
	fx := borgtest.New(t)
	base := t.TempDir()
	pw := filepath.Join(base, "pw")
	if err := os.WriteFile(pw, []byte("e2e pass\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(base, "src")
	if err := os.MkdirAll(src, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "f.txt"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(base, "cfg", "config.toml")
	h := newHarness(nil)
	h.app.ConfigPath = func() string { return cfgPath }
	h.app.LoadConfig = func(p string) (*config.Config, error) { return config.Load(p, config.DefaultEnv()) }
	h.app.Open = func(s Settings, log *slog.Logger) (Backend, error) {
		cl, err := adapter.NewClient(adapter.Config{Bin: fx.Bin, Repo: s.Repo, Env: fx.Env, Logger: log,
			Passphrase: adapter.Passphrase{File: s.PassphraseFile, Command: s.PassphraseCommand}})
		if err != nil {
			return nil, err
		}
		return newBorg(cl, s.IndexPath, log), nil
	}
	repo := filepath.Join(base, "repo")
	key := filepath.Join(base, "key.txt")
	if code := h.run("init", "--repo-path", repo, "--passphrase-file", pw, "--create-repo", "--export-key", key); code != ExitOK {
		t.Fatalf("init: %d %s", code, h.err.String())
	}
	if st, err := os.Stat(key); err != nil || st.Size() == 0 {
		t.Fatalf("key export: %v", err)
	}
	h.out.Reset()
	if code := h.run("run", "--name", "s1", src); code != ExitOK {
		t.Fatalf("run: %d %s", code, h.err.String())
	}
	h.out.Reset()
	if code := h.run("cat", "-s", "s1", filepath.Join(src, "f.txt")); code != ExitOK || h.out.String() != "data" {
		t.Fatalf("cat: %d %q %s", code, h.out.String(), h.err.String())
	}
}
