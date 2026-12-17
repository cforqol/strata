// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/config"
	"github.com/cforqol/strata/internal/policy"
)

// dirStore is a storage layer made of directory copies: a snapshot copies the
// repository directory, a rollback puts the copy back exactly.
type dirStore struct {
	repo, dir string
	mu        sync.Mutex
	calls     []string
}

func cp(args ...string) error {
	out, err := exec.CommandContext(context.Background(), "cp", append([]string{"-a"}, args...)...).CombinedOutput() // #nosec G204 -- test helper
	if err != nil {
		return errors.New(string(out))
	}
	return nil
}

func (d *dirStore) Snapshot(_ context.Context, name string) error {
	d.mu.Lock()
	d.calls = append(d.calls, "snapshot")
	d.mu.Unlock()
	if err := os.MkdirAll(d.dir, 0o700); err != nil {
		return err
	}
	return cp(d.repo, filepath.Join(d.dir, name))
}

func (d *dirStore) Rollback(_ context.Context, name string) error {
	d.mu.Lock()
	d.calls = append(d.calls, "rollback")
	d.mu.Unlock()
	if err := os.RemoveAll(d.repo); err != nil {
		return err
	}
	return cp(filepath.Join(d.dir, name), d.repo)
}

func (d *dirStore) Destroy(_ context.Context, name string) error {
	return os.RemoveAll(filepath.Join(d.dir, name))
}

func (d *dirStore) List(context.Context) ([]string, error) {
	es, err := os.ReadDir(d.dir)
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out, err
}

func (d *dirStore) Space(context.Context) (int64, int64, error) { return 1 << 40, 1 << 20, nil }

// flaky wraps the engine of a purge to inject failures.
type flaky struct {
	policy.PurgeRepo
	failCompact bool
	onRecreate  func(n int)
	n           int
}

func (f *flaky) Recreate(ctx context.Context, a string, ex []string) error {
	f.n++
	if f.onRecreate != nil {
		f.onRecreate(f.n)
	}
	return f.PurgeRepo.Recreate(ctx, a, ex)
}

func (f *flaky) Compact(ctx context.Context) error {
	if f.failCompact {
		return errors.New("simulated compact failure")
	}
	return f.PurgeRepo.Compact(ctx)
}

type flakyBackend struct {
	borgBackend
	f *flaky
}

func (b flakyBackend) PurgeRepo() policy.PurgeRepo { return b.f }

type purgeEnv struct {
	*jobEnv
	store  *dirStore
	flaky  *flaky
	secret string // snapshot-relative path of the secret
	other  string
}

func newPurgeEnv(t *testing.T) *purgeEnv {
	t.Helper()
	e := &purgeEnv{jobEnv: newJobEnv(t)}
	repo := e.cfg.Destination.RepoPath
	e.store = &dirStore{repo: repo, dir: filepath.Join(filepath.Dir(repo), "zfs-snapshots")}
	e.cfg.Destination.Dataset = "tank/backups/laptop"
	e.cfg.Destination.SafetyRetention = 30 * 24 * time.Hour
	e.cfg.Destination.AppendOnly = false
	e.h.app.Storage = func(config.Destination) policy.Storage { return e.store }
	inner := e.h.app.Open
	e.flaky = &flaky{}
	e.h.app.Open = func(s Settings, log *slog.Logger) (Backend, error) {
		b, err := inner(s, log)
		if err != nil {
			return nil, err
		}
		bb := b.(borgBackend)
		e.flaky.PurgeRepo = bb.cl
		return flakyBackend{borgBackend: bb, f: e.flaky}, nil
	}
	// Snapshots are built directly with fixed times: no sleeping for borg's one-second resolution.
	t0 := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC)
	base := map[string]string{"docs/a.txt": "alpha", "docs/keep/x.txt": "x"}
	withSecret := map[string]string{"docs/secret.key": "hunter2"}
	for k, v := range base {
		withSecret[k] = v
	}
	e.fx.Archive("one", t0, withSecret)
	e.fx.Archive("two", t0.Add(time.Hour), withSecret)
	e.fx.Archive("three", t0.Add(2*time.Hour), base) // the secret is in the first two snapshots only
	e.secret = "docs/secret.key"
	e.other = "docs/a.txt"
	return e
}

// present reports in which snapshots path exists, straight from the repository.
func (e *purgeEnv) present(t *testing.T, path string) []string {
	t.Helper()
	cl, err := adapter.NewClient(adapter.Config{Bin: e.fx.Bin, Repo: e.cfg.Destination.RepoPath, Env: e.fx.Env})
	if err != nil {
		t.Fatal(err)
	}
	l, err := cl.ListArchives(context.Background())
	if err != nil {
		t.Fatalf("the repository must stay usable: %v", err)
	}
	var in []string
	for _, a := range l.Archives {
		found := false
		stop := errors.New("stop")
		err := cl.WalkEntries(context.Background(), a.Name, path, func(adapter.Entry) error { found = true; return stop })
		if err != nil && !errors.Is(err, stop) {
			t.Fatal(err)
		}
		if found {
			in = append(in, a.Name)
		}
	}
	return in
}

func TestIntegrationPurgeEndToEnd(t *testing.T) {
	t.Parallel()
	e := newPurgeEnv(t)
	h := e.h
	if got := e.present(t, e.secret); len(got) != 2 {
		t.Fatalf("setup: secret should be in two snapshots, is in %v", got)
	}
	// Index everything first, so the purge has an index to invalidate.
	if code := h.run("index"); code != ExitOK {
		t.Fatalf("index: %d %s", code, h.err.String())
	}
	// Dry run changes nothing.
	if code := h.run("purge", "--dry-run", e.secret); code != ExitOK || !strings.Contains(h.out.String(), "Would rewrite 2") {
		t.Fatalf("dry run: %d %s %s", code, h.out.String(), h.err.String())
	}
	if got := e.present(t, e.secret); len(got) != 2 || len(e.store.calls) != 0 {
		t.Fatalf("dry run changed something: %v %v", got, e.store.calls)
	}
	h.out.Reset()
	h.err.Reset()
	if code := h.run("purge", "--confirm", e.secret, e.secret); code != ExitOK {
		t.Fatalf("purge: %d\n%s\n%s", code, h.out.String(), h.err.String())
	}
	if !strings.Contains(h.out.String(), "still inside the server's storage snapshots") {
		t.Errorf("the purge must say storage snapshots keep the data: %s", h.out.String())
	}
	if got := e.present(t, e.secret); len(got) != 0 {
		t.Fatalf("secret survives in %v", got)
	}
	if got := e.present(t, e.other); len(got) != 3 {
		t.Fatalf("unrelated file must stay in all snapshots: %v", got)
	}
	for i := 1; i <= 8; i++ {
		if !strings.Contains(h.err.String(), "step "+string(rune('0'+i))+":") {
			t.Errorf("step %d not reported:\n%s", i, h.err.String())
		}
	}
	names, _ := e.store.List(context.Background())
	if len(names) != 1 || !strings.HasPrefix(names[0], policy.SafetyPrefix) || !strings.Contains(h.out.String(), names[0]) {
		t.Errorf("safety snapshot must be kept and named: %v\n%s", names, h.out.String())
	}
	// The index no longer knows the path, and everything still works.
	h.out.Reset()
	if code := h.run("find", "secret.key"); code != ExitNotFound && code != ExitOK {
		t.Errorf("find: %d %s", code, h.err.String())
	}
	if strings.Contains(h.out.String(), "docs/secret.key") {
		t.Errorf("index still lists the purged file:\n%s", h.out.String())
	}
	if code := h.run("verify", "--structure"); code != ExitOK {
		t.Errorf("verify after purge: %d %s", code, h.err.String())
	}
	idx, _ := os.ReadFile(filepath.Join(filepath.Dir(e.state), "idx.sqlite"))
	if strings.Contains(string(idx), "secret.key") {
		t.Error("the index file still contains the purged name")
	}
}

func TestIntegrationPurgeFailureRestoresRepository(t *testing.T) {
	t.Parallel()
	e := newPurgeEnv(t)
	h := e.h
	e.flaky.failCompact = true
	if code := h.run("purge", "--confirm", e.secret, e.secret); code != ExitRepo || !strings.Contains(h.err.String(), "restored") {
		t.Fatalf("purge: %d\n%s", code, h.err.String())
	}
	if got := e.present(t, e.secret); len(got) != 2 {
		t.Fatalf("rollback must bring the secret back to every snapshot: %v", got)
	}
	if got := e.present(t, e.other); len(got) != 3 {
		t.Fatalf("other data: %v", got)
	}
	e.flaky.failCompact = false
	if code := h.run("verify", "--structure"); code != ExitOK {
		t.Fatalf("restored repository must verify: %d %s", code, h.err.String())
	}
	// And a second, clean attempt now works.
	if code := h.run("purge", "--confirm", e.secret, e.secret); code != ExitOK {
		t.Fatalf("retry: %d %s", code, h.err.String())
	}
}

func TestIntegrationPurgeInterruptRestoresRepository(t *testing.T) {
	t.Parallel()
	e := newPurgeEnv(t)
	h := e.h
	ctx, cancel := context.WithCancel(context.Background())
	e.flaky.onRecreate = func(n int) {
		if n == 2 { // after one snapshot was rewritten
			cancel()
		}
	}
	code := h.app.Run(ctx, []string{"purge", "--confirm", e.secret, e.secret})
	if code == ExitOK {
		t.Fatalf("an interrupted purge must not succeed:\n%s", h.err.String())
	}
	if got := e.present(t, e.secret); len(got) != 2 {
		t.Fatalf("interrupt must roll back to the full history: %v\n%s", got, h.err.String())
	}
	h.err.Reset()
	if code := h.run("verify", "--structure"); code != ExitOK {
		t.Fatalf("repository unusable after the interrupt: %d %s", code, h.err.String())
	}
}

func TestIntegrationPurgeRefusalsChangeNothing(t *testing.T) {
	t.Parallel()
	e := newPurgeEnv(t)
	h := e.h
	check := func(name string, wantCode int, wantErr string, args ...string) {
		t.Helper()
		h.err.Reset()
		h.out.Reset()
		if code := h.run(args...); code != wantCode || !strings.Contains(h.err.String(), wantErr) {
			t.Errorf("%s: %d %q", name, code, h.err.String())
		}
		if len(e.store.calls) != 0 {
			t.Errorf("%s: refusal took a storage snapshot: %v", name, e.store.calls)
		}
	}
	check("wrong confirmation", ExitConfig, "does not match", "purge", "--confirm", "docs", e.secret)
	h.app.In = strings.NewReader("")
	check("no confirmation", ExitConfig, "does not match", "purge", e.secret)
	h.app.In = strings.NewReader("nope\n")
	check("wrong prompt answer", ExitConfig, "does not match", "purge", e.secret)
	for _, bad := range []string{"/", ".", "a/../b", "a\nb"} {
		check("bad path "+bad, ExitConfig, "", "purge", "--confirm", bad, bad)
	}
	check("no argument", ExitConfig, "usage: strata purge", "purge")
	h.app.Mounted = func(config.Destination) string { return "mounted at /mnt/borg" }
	check("mounted", ExitConfig, "mounted", "purge", "--confirm", e.secret, e.secret)
	h.app.Mounted = nil
	e.cfg.Destination.AppendOnly = true
	check("append-only", ExitConfig, "append-only", "purge", "--confirm", e.secret, e.secret)
	e.cfg.Destination.AppendOnly = false
	e.cfg.Destination.Dataset = ""
	check("no dataset", ExitConfig, "safety snapshot", "purge", "--confirm", e.secret, e.secret)
	if code := h.run("purge", "--confirm", "no/such/path", "no/such/path"); code != ExitConfig {
		t.Errorf("without a dataset an unprotected purge is still refused: %d", code)
	}
	// Every refusal above left the repository exactly as it was (checked once: borg calls are the slow part).
	if got := e.present(t, e.secret); len(got) != 2 {
		t.Errorf("a refusal changed the repository: %v", got)
	}
}

func TestIntegrationPurgeNothingFound(t *testing.T) {
	t.Parallel()
	e := newPurgeEnv(t)
	h := e.h
	if code := h.run("purge", "--confirm", "no/such/path", "no/such/path"); code != ExitNotFound || !strings.Contains(h.err.String(), "none of the snapshots") {
		t.Fatalf("%d %s", code, h.err.String())
	}
	if names, _ := e.store.List(context.Background()); len(names) != 0 {
		t.Errorf("an unused safety snapshot must be dropped: %v", names)
	}
}

func TestIntegrationPurgeJSONAndWithoutSafetyNet(t *testing.T) {
	t.Parallel()
	e := newPurgeEnv(t)
	h := e.h
	e.cfg.Destination.Dataset = ""
	h.out.Reset()
	if code := h.run("--json", "purge", "--no-safety-snapshot", "--confirm", e.secret, e.secret); code != ExitOK {
		t.Fatalf("%d %s", code, h.err.String())
	}
	var doc struct {
		Command  string   `json:"command"`
		OK       bool     `json:"ok"`
		Affected []string `json:"affected"`
		Steps    []struct {
			N      int    `json:"step"`
			Status string `json:"status"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(h.out.Bytes(), &doc); err != nil || doc.Command != "purge" || !doc.OK || len(doc.Affected) != 2 || len(doc.Steps) != 8 {
		t.Fatalf("%v\n%s", err, h.out.String())
	}
	if doc.Steps[0].Status != "skipped" {
		t.Errorf("step 1 should be skipped without a dataset: %+v", doc.Steps[0])
	}
	if got := e.present(t, e.secret); len(got) != 0 {
		t.Errorf("still present: %v", got)
	}
}

func TestIntegrationForgetOneSnapshot(t *testing.T) {
	t.Parallel()
	e := newPurgeEnv(t)
	h := e.h
	check := func(wantCode int, wantErr string, args ...string) {
		t.Helper()
		h.err.Reset()
		h.out.Reset()
		if code := h.run(args...); code != wantCode || !strings.Contains(h.err.String(), wantErr) {
			t.Fatalf("%v: %d %q", args, code, h.err.String())
		}
	}
	check(ExitConfig, "does not match", "forget", "--confirm", "two", "one")
	check(ExitConfig, "usage: strata forget", "forget")
	e.cfg.Destination.AppendOnly = true
	check(ExitConfig, "append-only", "forget", "--confirm", "one", "one")
	e.cfg.Destination.AppendOnly = false
	if code := h.run("forget", "--confirm", "one", "one"); code != ExitOK || !strings.Contains(h.out.String(), "Deleted snapshot one") {
		t.Fatalf("forget: %d %s %s", code, h.out.String(), h.err.String())
	}
	h.out.Reset()
	if code := h.run("--json", "list"); code != ExitOK || strings.Contains(h.out.String(), `"name": "one"`) || !strings.Contains(h.out.String(), `"name": "two"`) || !strings.Contains(h.out.String(), `"name": "three"`) {
		t.Fatalf("exactly one snapshot must be gone:\n%s", h.out.String())
	}
	if names, _ := e.store.List(context.Background()); len(names) != 1 {
		t.Errorf("safety snapshot expected: %v", names)
	}
	e.flaky.failCompact = true
	check(ExitRepo, "restored", "forget", "--confirm", "two", "two")
	e.flaky.failCompact = false
	h.out.Reset()
	if code := h.run("--json", "list"); code != ExitOK || !strings.Contains(h.out.String(), `"name": "two"`) {
		t.Fatalf("rollback must bring snapshot two back:\n%s", h.out.String())
	}
	check(ExitNotFound, "", "forget", "--confirm", "ghost", "ghost")
}

func TestBorgMountDetection(t *testing.T) {
	// The real format of a borg mount: fstype fuse.borgfs, source borgfs.
	info := "36 25 0:31 / /mnt/b ro,nosuid,nodev,relatime shared:5 - fuse.borgfs borgfs ro,user_id=1000,group_id=1000\n" +
		"40 25 0:32 / /home rw - ext4 /dev/sda1 rw\n"
	if got := borgMount(info); !strings.Contains(got, "/mnt/b") {
		t.Errorf("%q", got)
	}
	plain := "37 25 0:33 / /mnt/c ro,nosuid - fuse borgfs ro,user_id=1000\n"
	if got := borgMount(plain); !strings.Contains(got, "/mnt/c") {
		t.Errorf("fstype fuse with source borgfs must count too: %q", got)
	}
	if got := borgMount("38 25 0:34 / /mnt/d rw - fuse sshfs rw\n"); got != "" {
		t.Errorf("another FUSE filesystem is not a borg mount: %q", got)
	}
	if got := borgMount("40 25 0:32 / /home rw - ext4 /dev/sda1 rw\ngarbage\n\n"); got != "" {
		t.Errorf("not a borg mount: %q", got)
	}
	if got := borgMount("1 2 0:3 / - fuse.borgfs borgfs rw\n"); got == "" {
		t.Error("a short line still counts")
	}
}

type lockedBackend struct {
	Backend
	owners []adapter.LockOwner
	err    error
}

func (l lockedBackend) LiveLocks() ([]adapter.LockOwner, error) { return l.owners, l.err }

func TestMountedReasonUsesTheRepositoryLock(t *testing.T) {
	a := &App{MountInfo: func() string { return "" }} // hermetic: never the host mount table
	d := config.Destination{RepoPath: "/r"}
	if got := a.mountedReason(d, lockedBackend{owners: []adapter.LockOwner{{PID: 4242}}}); !strings.Contains(got, "4242") {
		t.Errorf("a live lock holder blocks the rewrite: %q", got)
	}
	if got := a.mountedReason(d, lockedBackend{}); strings.Contains(got, "process") {
		t.Errorf("no lock holders: %q", got)
	}
	if got := a.mountedReason(d, lockedBackend{err: errors.New("unreadable")}); strings.Contains(got, "process") {
		t.Errorf("an unreadable roster must not invent a holder: %q", got)
	}
	if got := a.mountedReason(d, &fakeBackend{}); strings.Contains(got, "process") {
		t.Errorf("%q", got)
	}
}

func TestPurgeRefusesWhileARunHoldsTheLock(t *testing.T) {
	t.Parallel()
	e := newPurgeEnv(t)
	h := e.h
	lock := filepath.Join(t.TempDir(), "run.lock")
	h.app.LockPath = func() string { return lock }
	unlock, ok, err := policy.FileLock(lock)
	if err != nil || !ok {
		t.Fatal(err)
	}
	if code := h.run("purge", "--confirm", e.secret, e.secret); code != ExitConfig || !strings.Contains(h.err.String(), "holds the local lock") {
		t.Errorf("purge: %d %s", code, h.err.String())
	}
	h.err.Reset()
	if code := h.run("forget", "--confirm", "one", "one"); code != ExitConfig || !strings.Contains(h.err.String(), "holds the local lock") {
		t.Errorf("forget: %d %s", code, h.err.String())
	}
	if len(e.store.calls) != 0 {
		t.Errorf("a busy refusal must not take a storage snapshot: %v", e.store.calls)
	}
	unlock()
	if code := h.run("purge", "--dry-run", e.secret); code != ExitOK {
		t.Errorf("after the run ends the lock is free again: %d %s", code, h.err.String())
	}
}

func TestConfirmationFromPipe(t *testing.T) {
	a := &App{Err: &strings.Builder{}, In: strings.NewReader("docs/x\nmore\n")}
	if got := a.confirmation("", "p: "); got != "docs/x" {
		t.Errorf("%q", got)
	}
	if got := a.confirmation("flag", "p: "); got != "flag" {
		t.Errorf("%q", got)
	}
	if got := (&App{Err: &strings.Builder{}}).confirmation("", "p: "); got != "" {
		t.Errorf("no input must not confirm: %q", got)
	}
}

func TestDefaultCaptureAndStorageWiring(t *testing.T) {
	out, err := defaultCapture(context.Background(), []string{"echo", "hi"})
	if err != nil || strings.TrimSpace(string(out)) != "hi" {
		t.Fatalf("%q %v", out, err)
	}
	if _, err := defaultCapture(context.Background(), []string{"sh", "-c", "echo oops >&2; exit 3"}); err == nil || !strings.Contains(err.Error(), "oops") {
		t.Errorf("stderr excerpt expected: %v", err)
	}
	if _, err := defaultCapture(context.Background(), nil); err == nil {
		t.Error("empty command")
	}
	a := &App{}
	if a.storageFor(config.Destination{}) != nil {
		t.Error("no dataset, no storage")
	}
	z, ok := a.storageFor(config.Destination{Dataset: "tank/b", Host: "nas", StorageAdmin: "root@nas"}).(policy.ZFS)
	if !ok || strings.Join(z.Admin, " ") != "ssh -o BatchMode=yes -o ConnectTimeout=10 -- root@nas" {
		t.Errorf("%+v", z)
	}
	z = a.storageFor(config.Destination{Dataset: "tank/b", Host: "nas"}).(policy.ZFS)
	if z.Admin[len(z.Admin)-1] != "nas" {
		t.Errorf("remote default admin target: %v", z.Admin)
	}
	z = a.storageFor(config.Destination{Dataset: "tank/b"}).(policy.ZFS)
	if z.Admin != nil {
		t.Errorf("local dataset runs locally: %v", z.Admin)
	}
}

func TestPurgeNeedsConfiguration(t *testing.T) {
	h := newHarness(map[string]string{"STRATA_REPO": "r"})
	for _, cmd := range []string{"purge", "forget"} {
		if code := h.run(cmd, "x"); code != ExitConfig || !strings.Contains(h.err.String(), "needs the configuration file") {
			t.Errorf("%s: %d %s", cmd, code, h.err.String())
		}
		h.err.Reset()
	}
}

func TestLocalSpaceMeasuresRepository(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f"), make([]byte, 1000), 0o600); err != nil {
		t.Fatal(err)
	}
	free, need, err := localSpace(dir)
	if err != nil || need != 1000 || free <= 0 {
		t.Fatalf("%d %d %v", free, need, err)
	}
	if _, _, err := localSpace(filepath.Join(dir, "missing")); err == nil {
		t.Error("missing repository")
	}
}
