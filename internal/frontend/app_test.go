// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/borgtest"
	"github.com/cforqol/strata/internal/config"
	"github.com/cforqol/strata/internal/core"
)

func TestMain(m *testing.M) {
	code := m.Run()
	borgtest.Cleanup()
	os.Exit(code)
}

type fakeBackend struct {
	snaps   []core.Snapshot
	snapErr error
	openErr error
	content string
	opened  [2]string
	created struct {
		name  string
		paths []string
		opts  adapter.CreateOptions
	}
	createRes adapter.CreateResult
	createErr error

	initMode, exportDest string
	initErr, exportErr   error
}

func (f *fakeBackend) Subtree(context.Context, string, string, int) ([]core.Node, error) {
	return nil, nil
}
func (f *fakeBackend) Versions(context.Context, string, int) (core.VersionList, error) {
	return core.VersionList{}, nil
}
func (f *fakeBackend) Restore(context.Context, string, string, string) (bool, error) {
	return false, nil
}
func (f *fakeBackend) Snapshots(context.Context) ([]core.Snapshot, error) { return f.snaps, f.snapErr }
func (f *fakeBackend) Resolve(context.Context, string, string) (core.Node, error) {
	return core.Node{}, nil
}
func (f *fakeBackend) Children(context.Context, string, string) ([]core.Node, error) { return nil, nil }
func (f *fakeBackend) Open(_ context.Context, s, p string) (io.ReadCloser, error) {
	f.opened = [2]string{s, p}
	if f.openErr != nil {
		return nil, f.openErr
	}
	return io.NopCloser(strings.NewReader(f.content)), nil
}
func (f *fakeBackend) Create(_ context.Context, n string, p []string, o adapter.CreateOptions) (adapter.CreateResult, error) {
	f.created.name, f.created.paths, f.created.opts = n, p, o
	return f.createRes, f.createErr
}

var epoch = time.Date(2024, 11, 22, 12, 0, 0, 0, time.UTC)

type harness struct {
	app      *App
	out, err *bytes.Buffer
	be       *fakeBackend
	settings Settings
}

func newHarness(env map[string]string) *harness {
	h := &harness{out: &bytes.Buffer{}, err: &bytes.Buffer{}, be: &fakeBackend{}}
	h.app = &App{
		Out: h.out, Err: h.err, Version: "9.9.9", Commit: "abc",
		Getenv: func(k string) string { return env[k] },
		Now:    func() time.Time { return epoch },
		Loc:    time.UTC,
		// Hermetic: never read the host mount table (another test may hold a real mount).
		MountInfo: func() string { return "" },
		Open:      func(s Settings, _ *slog.Logger) (Backend, error) { h.settings = s; return h.be, nil },
		LoadConfig: func(p string) (*config.Config, error) {
			return nil, &config.Error{File: p, Msg: "cannot read configuration: no such file", Err: os.ErrNotExist}
		},
		ConfigPath: func() string { return "default-config.toml" },
	}
	return h
}

func (h *harness) run(args ...string) int { return h.app.Run(context.Background(), args) }

func TestVersionHelpAndUnconfigured(t *testing.T) {
	h := newHarness(nil)
	if h.run("--version") != 0 || h.out.String() != "strata 9.9.9 abc\n" {
		t.Fatalf("version: %q", h.out.String())
	}
	h = newHarness(nil)
	if h.run() != ExitOK || !strings.Contains(h.out.String(), "strata init") {
		t.Fatalf("home view must teach: %q", h.out.String())
	}
	for _, a := range []string{"-h", "help"} {
		h = newHarness(map[string]string{"STRATA_REPO": "r"})
		if h.run(a) != ExitOK || !strings.Contains(h.out.String(), "usage: strata") {
			t.Fatalf("%s: %q", a, h.out.String())
		}
	}
	h = newHarness(nil)
	if h.run("--bogus") != ExitConfig || !strings.Contains(h.err.String(), "usage") {
		t.Fatalf("bad flag: %q", h.err.String())
	}
	h = newHarness(nil)
	if h.run("list") != ExitConfig || !strings.Contains(h.err.String(), "--repo") {
		t.Fatalf("missing repo: %q", h.err.String())
	}
	h = newHarness(map[string]string{"STRATA_REPO": "r"})
	if h.run("frobnicate") != ExitConfig || !strings.Contains(h.err.String(), "unknown command") {
		t.Fatalf("unknown: %q", h.err.String())
	}
}

func TestSettingsFromConfigFile(t *testing.T) {
	h := newHarness(nil)
	var gotPath string
	h.app.LoadConfig = func(p string) (*config.Config, error) {
		gotPath = p
		return &config.Config{Destination: config.Destination{Host: "nas", User: "u", RepoPath: "/r", PassphraseFile: "/pw"}}, nil
	}
	if h.run("list") != ExitOK || gotPath != "default-config.toml" ||
		h.settings.Repo != "ssh://u@nas/r" || h.settings.PassphraseFile != "/pw" {
		t.Fatalf("%q %+v", gotPath, h.settings)
	}
	h.run("--config", "mine.toml", "list")
	if gotPath != "mine.toml" {
		t.Fatalf("explicit --config ignored: %q", gotPath)
	}
	h.app.LoadConfig = func(p string) (*config.Config, error) {
		return &config.Config{Destination: config.Destination{RepoPath: "/r", PassphraseCommand: []string{"pass", "show"}}}, nil
	}
	h.run("list")
	if len(h.settings.PassphraseCommand) != 2 {
		t.Fatalf("%+v", h.settings)
	}
	// An invalid file is a configuration error with its exact location, not "not configured".
	h.err.Reset()
	h.app.LoadConfig = func(p string) (*config.Config, error) {
		return nil, &config.Error{File: p, Line: 7, Msg: "unknown key bogus"}
	}
	if code := h.run("list"); code != ExitConfig || !strings.Contains(h.err.String(), "default-config.toml:7: unknown key bogus") {
		t.Fatalf("%d %q", code, h.err.String())
	}
	// An explicit --config that is missing is an error too, never the friendly home view.
	h.err.Reset()
	h.app.LoadConfig = func(p string) (*config.Config, error) {
		return nil, &config.Error{File: p, Msg: "gone", Err: os.ErrNotExist}
	}
	if code := h.run("--config", "x.toml"); code != ExitConfig || !strings.Contains(h.err.String(), "x.toml") {
		t.Fatalf("%d %q", code, h.err.String())
	}
	// Flags beat the file.
	h.app.LoadConfig = func(p string) (*config.Config, error) { t.Fatal("config read despite --repo"); return nil, nil }
	h.run("--repo", "r", "list")
}

func TestSettingsFromFlagsAndEnv(t *testing.T) {
	h := newHarness(map[string]string{"STRATA_REPO": "env-repo", "STRATA_PASSPHRASE_FILE": "env-pw"})
	h.run("list")
	if h.settings.Repo != "env-repo" || h.settings.PassphraseFile != "env-pw" {
		t.Fatalf("%+v", h.settings)
	}
	h.run("--repo", "flag-repo", "--passphrase-file", "flag-pw", "--verbose", "list")
	if h.settings.Repo != "flag-repo" || h.settings.PassphraseFile != "flag-pw" {
		t.Fatalf("%+v", h.settings)
	}
	// No command with a repository configured shows the snapshot list.
	h = newHarness(map[string]string{"STRATA_REPO": "r"})
	if h.run() != ExitOK || !strings.Contains(h.out.String(), "No snapshots") {
		t.Fatalf("%q", h.out.String())
	}
	h.app.Open = func(Settings, *slog.Logger) (Backend, error) {
		return nil, &adapter.Error{Kind: adapter.KindNotInstalled}
	}
	if h.run("list") != ExitConfig {
		t.Fatal("open failure must map through classify")
	}
}

func TestList(t *testing.T) {
	h := newHarness(map[string]string{"STRATA_REPO": "r"})
	h.be.snaps = []core.Snapshot{
		{Name: "new\x1b[31m", Time: epoch.Add(-90 * time.Second)},
		{Name: "mid", Time: epoch.Add(-3 * time.Hour)},
		{Name: "old", Time: epoch.Add(-72 * time.Hour)},
		{Name: "fresh", Time: epoch.Add(-time.Second)},
		{Name: "future", Time: epoch.Add(time.Hour)},
	}
	if h.run("list") != ExitOK {
		t.Fatal(h.err.String())
	}
	out := h.out.String()
	for _, want := range []string{"SNAPSHOT", "new?[31m", "UTC", "1m ago", "3h ago", "3d ago", "just now", "in the future", "2024-11-22 11:58:30"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b") {
		t.Error("control characters leaked to the terminal")
	}
	if h.run("list", "extra") != ExitConfig {
		t.Error("list with arguments accepted")
	}
	h.be.snapErr = &adapter.Error{Kind: adapter.KindUnreachable, Op: "list"}
	h.err.Reset()
	if code := h.run("list"); code != ExitUnreachable || !strings.Contains(h.err.String(), "hint:") {
		t.Errorf("code %d %q", code, h.err.String())
	}
}

func TestCat(t *testing.T) {
	h := newHarness(map[string]string{"STRATA_REPO": "r"})
	h.be.content = "data\x00\xff"
	h.be.snaps = []core.Snapshot{{Name: "newest", Time: epoch}, {Name: "older", Time: epoch.Add(-time.Hour)}}
	if h.run("cat", "docs/a b.txt") != ExitOK || h.out.String() != "data\x00\xff" || h.be.opened != [2]string{"newest", "docs/a b.txt"} {
		t.Fatalf("%q %v", h.out.String(), h.be.opened)
	}
	h.run("cat", "-s", "older", "x")
	if h.be.opened != [2]string{"older", "x"} {
		t.Fatalf("%v", h.be.opened)
	}
	h.be.snaps = []core.Snapshot{{Name: "d2", Time: epoch}, {Name: "d1", Time: epoch.Add(-48 * time.Hour)}}
	h.app.Loc = time.UTC
	h.run("cat", "-s", "@~1d", "x")
	if h.be.opened[0] != "d1" {
		t.Fatalf("relative selector: %v", h.be.opened)
	}
	h.run("cat", "-s", "@2024-11-21", "x")
	if h.be.opened[0] != "d1" {
		t.Fatalf("date selector: %v", h.be.opened)
	}
	h.be.snaps = []core.Snapshot{{Name: "newest", Time: epoch}, {Name: "older", Time: epoch.Add(-time.Hour)}}
	if h.run("cat") != ExitConfig || h.run("cat", "a", "b") != ExitConfig {
		t.Error("bad usage accepted")
	}
	h.be.openErr = core.ErrPathNotFound
	if h.run("cat", "-s", "older", "x") != ExitNotFound {
		t.Error("missing path must be ExitNotFound")
	}
	h.be.openErr = nil
	h.be.snaps = nil
	if h.run("cat", "-s", "@~") != ExitConfig {
		t.Error("bad selector must be a configuration error")
	}
	if h.run("cat", "x") != ExitNotFound || !strings.Contains(h.err.String(), "no snapshots") {
		t.Errorf("empty repo: %q", h.err.String())
	}
	h.be.snapErr = &adapter.Error{Kind: adapter.KindAuth}
	if h.run("cat", "x") != ExitRepo {
		t.Error("auth must be ExitRepo")
	}
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) {
	return 0, &adapter.Error{Kind: adapter.KindCorruption, Op: "extract"}
}
func (brokenReader) Close() error { return nil }

type brokenBackend struct{ fakeBackend }

func (brokenBackend) Open(context.Context, string, string) (io.ReadCloser, error) {
	return brokenReader{}, nil
}

func TestCatStreamFailureIsReported(t *testing.T) {
	h := newHarness(map[string]string{"STRATA_REPO": "r"})
	bb := &brokenBackend{}
	bb.snaps = []core.Snapshot{{Name: "s", Time: epoch}}
	h.app.Open = func(Settings, *slog.Logger) (Backend, error) { return bb, nil }
	if code := h.run("cat", "-s", "s", "x"); code != ExitRepo || !strings.Contains(h.err.String(), "damage") {
		t.Fatalf("code %d %q", code, h.err.String())
	}
}

func TestRun(t *testing.T) {
	h := newHarness(map[string]string{"STRATA_REPO": "r"})
	h.be.createRes = adapter.CreateResult{Name: "strata-20241122T120000Z", Files: 3, OriginalSize: 10, DedupSize: 5, Duration: 1500 * time.Millisecond}
	if h.run("run", "some dir/x", "/abs/y") != ExitOK {
		t.Fatal(h.err.String())
	}
	c := h.be.created
	if c.name != "strata-20241122T120000Z" || !c.opts.OneFileSystem || len(c.paths) != 2 || !filepath.IsAbs(c.paths[0]) ||
		!strings.HasSuffix(c.paths[0], "some dir/x") || c.paths[1] != "/abs/y" {
		t.Fatalf("%+v", c)
	}
	if !strings.Contains(h.out.String(), "3 files") {
		t.Fatalf("%q", h.out.String())
	}
	h.run("run", "--name", "mine", "--one-file-system=false", "p")
	if h.be.created.name != "mine" || h.be.created.opts.OneFileSystem {
		t.Fatalf("%+v", h.be.created)
	}
	if h.run("run") != ExitConfig {
		t.Error("run without paths accepted")
	}
	h.be.createRes.Warnings = true
	h.err.Reset()
	if h.run("run", "p") != ExitPartial || !strings.Contains(h.err.String(), "could not be read") {
		t.Errorf("warnings must be partial: %q", h.err.String())
	}
	h.be.createErr = &adapter.Error{Kind: adapter.KindExists, Op: "create"}
	if h.run("run", "p") != ExitRepo {
		t.Error("create failure must be ExitRepo")
	}
}

func TestClassifyMatrix(t *testing.T) {
	for err, want := range map[error]int{
		context.Canceled: ExitInterrupted,
		&adapter.Error{Kind: adapter.KindCanceled}:     ExitInterrupted,
		&core.PathError{Err: core.ErrNotDir}:           ExitNotFound,
		&config.Error{File: "c", Msg: "m"}:             ExitConfig,
		core.ErrInvalidPath:                            ExitNotFound,
		&adapter.Error{Kind: adapter.KindUnreachable}:  ExitUnreachable,
		&adapter.Error{Kind: adapter.KindNotInstalled}: ExitConfig,
		&adapter.Error{Kind: adapter.KindUnsupported}:  ExitConfig,
		&adapter.Error{Kind: adapter.KindAuth}:         ExitRepo,
		&adapter.Error{Kind: adapter.KindLock}:         ExitRepo,
		&adapter.Error{Kind: adapter.KindCorruption}:   ExitRepo,
		errors.New("something else"):                   ExitRepo,
	} {
		if got, _ := classify(err); got != want {
			t.Errorf("%v: %d want %d", err, got, want)
		}
	}
}

// End to end against real borg: run, list, cat with an encrypted repository.
func TestIntegrationRunListCat(t *testing.T) {
	t.Parallel()
	fx := borgtest.SharedEncrypted(t)
	// The repository is shared by the whole process: a repeated run (-count) needs its own name.
	snapName := "e2e-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	pw := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(pw, []byte(borgtest.EncryptedPassphrase+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(t.TempDir(), "my files")
	if err := os.MkdirAll(src, 0o750); err != nil {
		t.Fatal(err)
	}
	hostile := "it's `x` $y.txt"
	if err := os.WriteFile(filepath.Join(src, hostile), []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	var env []string
	for _, kv := range fx.Env {
		if !strings.HasPrefix(kv, "BORG_PASSPHRASE=") {
			env = append(env, kv)
		}
	}
	// A dedicated writable repository would be slower; the shared one only gains a snapshot.
	h := newHarness(map[string]string{"STRATA_REPO": fx.Repo, "STRATA_PASSPHRASE_FILE": pw})
	h.app.Now = func() time.Time { return time.Now() }
	h.app.Open = func(s Settings, log *slog.Logger) (Backend, error) {
		cl, err := adapter.NewClient(adapter.Config{Bin: fx.Bin, Repo: s.Repo, Env: env, Logger: log,
			Passphrase: adapter.Passphrase{File: s.PassphraseFile}})
		if err != nil {
			return nil, err
		}
		return newBorg(cl, s.IndexPath, log), nil
	}
	if code := h.run("run", "--name", snapName, src); code != ExitOK {
		t.Fatalf("run: %d %s", code, h.err.String())
	}
	h.out.Reset()
	if code := h.run("list"); code != ExitOK || !strings.Contains(h.out.String(), snapName) {
		t.Fatalf("list: %d %q %s", code, h.out.String(), h.err.String())
	}
	h.out.Reset()
	if code := h.run("cat", "-s", snapName, filepath.Join(src, hostile)); code != ExitOK || h.out.String() != "payload" {
		t.Fatalf("cat: %d %q %s", code, h.out.String(), h.err.String())
	}
	h.out.Reset()
	if code := h.run("cat", "-s", "e2e-snap", "nope/missing"); code != ExitNotFound {
		t.Fatalf("missing: %d", code)
	}
	if code := h.run("--passphrase-file", filepath.Join(t.TempDir(), "absent"), "list"); code != ExitRepo {
		t.Fatalf("bad passphrase file: %d", code)
	}
}

func TestOpenBorgValidatesSettings(t *testing.T) {
	if _, err := openBorg(Settings{}, slog.Default()); err == nil {
		t.Fatal("empty repository accepted")
	}
	if b, err := openBorg(Settings{Repo: "somewhere"}, slog.Default()); err != nil || b == nil {
		t.Fatalf("%v", err)
	}
}
