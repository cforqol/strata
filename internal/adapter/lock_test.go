// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/borgtest"
)

func repoWithRoster(t *testing.T, roster string) string {
	t.Helper()
	d := t.TempDir()
	if roster != "" {
		if err := os.WriteFile(filepath.Join(d, "lock.roster"), []byte(roster), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return d
}

func lockClient(t *testing.T, repo string, fe *fakeExec, alive bool) *Client {
	t.Helper()
	return newTestClient(t, fe, func(c *Config) {
		c.Repo = repo
		c.Hostname = func() (string, error) { return "box.lan", nil }
		c.PIDAlive = func(int) bool { return alive }
	})
}

func TestIsLocalRepo(t *testing.T) {
	for repo, want := range map[string]bool{
		"relative/repo": true, "ssh://u@h/./r": false, "u@h:repo": false, "h:/r": false,
	} {
		if isLocalRepo(repo) != want {
			t.Errorf("%q: want %v", repo, want)
		}
	}
}

func TestLocksParsing(t *testing.T) {
	c := lockClient(t, repoWithRoster(t, `{"exclusive":[["box.lan@1",42,0]],"shared":[["box@2",43,7]]}`), nil, false)
	got, err := c.Locks()
	if err != nil || len(got) != 2 || !got[0].Exclusive || got[0].PID != 42 || got[1].Exclusive || got[1].TID != 7 {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := lockClient(t, repoWithRoster(t, ""), nil, false).Locks(); got != nil || err != nil {
		t.Fatalf("no roster: %v %v", got, err)
	}
	for name, doc := range map[string]string{"junk": `{`, "bad record": `{"exclusive":[["h","x",0]]}`, "zero pid": `{"exclusive":[["h",0,0]]}`, "huge pid": `{"exclusive":[["h",99999999999,0]]}`, "fractional pid": `{"exclusive":[["h",1.5,0]]}`} {
		if _, err := lockClient(t, repoWithRoster(t, doc), nil, false).Locks(); !errors.Is(err, KindProtocol) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := lockClient(t, "u@h:repo", nil, false).Locks(); !errors.Is(err, KindLock) {
		t.Errorf("remote: %v", err)
	}
	d := t.TempDir() // roster is a directory: unreadable
	if err := os.Mkdir(filepath.Join(d, "lock.roster"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := lockClient(t, d, nil, false).Locks(); !errors.Is(err, KindUnknown) {
		t.Errorf("unreadable: %v", err)
	}
}

func TestClearStaleLocksDecisions(t *testing.T) {
	ctx := context.Background()
	roster := `{"exclusive":[["box.lan@1",42,0]]}`

	fe := &fakeExec{next: canned("", 0, "")}
	repo := repoWithRoster(t, roster)
	n, err := lockClient(t, repo, fe, false).ClearStaleLocks(ctx)
	want := "borg --log-json break-lock --lock-wait 1 -- " + repo
	if err != nil || n != 1 || len(fe.calls) != 1 || strings.Join(fe.calls[0].Argv, " ") != want {
		t.Fatalf("n=%d err=%v calls=%v", n, err, fe.calls)
	}

	fe = &fakeExec{next: canned("", 0, "")} // live owner: refused, borg never invoked
	if _, err := lockClient(t, repoWithRoster(t, roster), fe, true).ClearStaleLocks(ctx); !errors.Is(err, KindLock) || len(fe.calls) != 0 {
		t.Fatalf("live owner: %v calls=%d", err, len(fe.calls))
	}
	fe = &fakeExec{next: canned("", 0, "")} // other host: refused
	if _, err := lockClient(t, repoWithRoster(t, `{"exclusive":[["other@1",42,0]]}`), fe, false).ClearStaleLocks(ctx); !errors.Is(err, KindLock) || len(fe.calls) != 0 {
		t.Fatalf("other host: %v", err)
	}
	fe = &fakeExec{next: canned("", 0, "")} // no locks: nothing to do
	if n, err := lockClient(t, repoWithRoster(t, ""), fe, false).ClearStaleLocks(ctx); n != 0 || err != nil || len(fe.calls) != 0 {
		t.Fatalf("no locks: %d %v", n, err)
	}
	c := lockClient(t, repoWithRoster(t, roster), &fakeExec{next: canned("", 0, "")}, false)
	c.cfg.Hostname = func() (string, error) { return "", errors.New("no") }
	if _, err := c.ClearStaleLocks(ctx); !errors.Is(err, KindLock) {
		t.Fatalf("hostname: %v", err)
	}
	if _, err := lockClient(t, "u@h:r", nil, false).ClearStaleLocks(ctx); !errors.Is(err, KindLock) {
		t.Fatalf("remote: %v", err)
	}
	c = lockClient(t, repoWithRoster(t, roster), &fakeExec{next: canned("", 2, "boom")}, false)
	if _, err := c.ClearStaleLocks(ctx); err == nil {
		t.Fatal("break-lock failure swallowed")
	}
}

func TestPidAliveAndSameHost(t *testing.T) {
	if !pidAlive(os.Getpid()) || pidAlive(1<<22+12345) {
		t.Fatal("pidAlive wrong")
	}
	if !sameHost("box.lan@123", "box.lan") || sameHost("box.lan@1", "box") || sameHost("box.other.org@1", "box") || sameHost("box@1", "box.lan") || sameHost("@1", "") || sameHost("x@1", "box") {
		t.Fatal("sameHost wrong")
	}
}

// Real borg: a crashed lock holder leaves a lock that is cleared; a live one is not.
func TestIntegrationStaleLock(t *testing.T) {
	fx := borgtest.New(t)
	c := clientFor(t, fx, nil)
	cmd := exec.CommandContext(context.Background(), fx.Bin, "with-lock", fx.Repo, "sleep", "60") // #nosec G204 -- test
	cmd.Env = append(os.Environ(), fx.Env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := false
	reap := func() {
		if !reaped {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_ = cmd.Wait()
			reaped = true
		}
	}
	defer reap()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if o, _ := c.Locks(); len(o) > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("lock never appeared")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if _, err := c.ListArchives(context.Background()); !errors.Is(err, KindLock) {
		t.Fatalf("locked repo must report lock error: %v", err)
	}
	if _, err := c.ClearStaleLocks(context.Background()); !errors.Is(err, KindLock) {
		t.Fatalf("live holder must not be cleared: %v", err)
	}
	reap() // crash the holder: the lock stays behind
	// Standalone borg binaries run the work in a child of the process we
	// killed; give it a moment to disappear before expecting a clean roster.
	var n int
	var err error
	for stop := time.Now().Add(10 * time.Second); ; {
		if n, err = c.ClearStaleLocks(context.Background()); err == nil || time.Now().After(stop) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil || n != 1 {
		t.Fatalf("clear: %d %v", n, err)
	}
	if _, err := c.ListArchives(context.Background()); err != nil {
		t.Fatalf("repo still unusable: %v", err)
	}
}

// A process that exited but was not reaped is a zombie: it holds no lock.
func TestPidAliveTreatsZombiesAsGone(t *testing.T) {
	cmd := exec.CommandContext(context.Background(), "true") // #nosec G204 -- test
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Wait() }()
	deadline := time.Now().Add(5 * time.Second)
	for pidAlive(cmd.Process.Pid) {
		if time.Now().After(deadline) {
			t.Fatal("an exited, unreaped child still counts as alive")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
