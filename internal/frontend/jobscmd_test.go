// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/borgtest"
	"github.com/cforqol/strata/internal/config"
	"github.com/cforqol/strata/internal/policy"
)

type jobEnv struct {
	fx    *borgtest.Fixture
	h     *harness
	cfg   *config.Config
	src   string
	state string
	ran   [][]string
}

// newJobEnv wires an App to a real local repository and a configuration with
// two jobs ("docs" and "usb").
func newJobEnv(t *testing.T) *jobEnv {
	t.Helper()
	fx := borgtest.New(t)
	base := t.TempDir()
	src := filepath.Join(base, "src")
	for rel, body := range map[string]string{"docs/a.txt": "alpha", "docs/.cache/skip.txt": "cache", "docs/keep/x.txt": "x", "docs/private/.nobackup": "", "docs/private/secret.txt": "s"} {
		p := filepath.Join(src, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	e := &jobEnv{fx: fx, src: src, state: filepath.Join(base, "state", "state.json")}
	e.cfg = &config.Config{
		Destination: config.Destination{RepoPath: fx.Repo, WakeTimeout: 20 * time.Second},
		Jobs: []config.Job{
			{Name: "docs", Paths: []string{filepath.Join(src, "docs")}, Exclude: config.DefaultExcludes, Retention: "daily=7", Compression: "zstd,3"},
			{Name: "usb", Paths: []string{filepath.Join(base, "not-mounted")}, Exclude: config.DefaultExcludes, Retention: "daily=7", Compression: "zstd,3"},
		},
	}
	e.h = newHarness(map[string]string{})
	e.h.app.Now = time.Now
	e.h.app.LoadConfig = func(string) (*config.Config, error) { return e.cfg, nil }
	e.h.app.StatePath = func() string { return e.state }
	e.h.app.LockPath = func() string { return filepath.Join(base, "state", "run.lock") }
	e.h.app.IndexPath = func() string { return filepath.Join(base, "state", "idx.sqlite") }
	e.h.app.RunCmd = func(_ context.Context, argv []string) error { e.ran = append(e.ran, argv); return nil }
	e.h.app.Open = func(s Settings, log *slog.Logger) (Backend, error) {
		cl, err := adapter.NewClient(adapter.Config{Bin: fx.Bin, Repo: s.Repo, Env: fx.Env, Logger: log})
		if err != nil {
			return nil, err
		}
		return newBorg(cl, s.IndexPath, log), nil
	}
	return e
}

func TestIntegrationRunJobsEndToEnd(t *testing.T) {
	t.Parallel()
	e := newJobEnv(t)
	h := e.h
	e.cfg.Jobs[0].PreHook = []string{"mount-helper", "up"}
	e.cfg.Jobs[0].PostHook = []string{"mount-helper", "down"}
	if code := h.run("run"); code != ExitPartial {
		t.Fatalf("run: %d (the unmounted job makes it partial)\n%s\n%s", code, h.out.String(), h.err.String())
	}
	out, errs := h.out.String(), h.err.String()
	if !strings.Contains(out, "docs") || !strings.Contains(out, "ok") || !strings.Contains(out, "usb") || !strings.Contains(out, "skipped") ||
		!strings.Contains(errs, "job usb skipped") {
		t.Fatalf("report:\n%s\n%s", out, errs)
	}
	if len(e.ran) != 2 || e.ran[0][1] != "up" || e.ran[1][1] != "down" {
		t.Fatalf("hooks: %v", e.ran)
	}
	// The snapshot is named after the job; defaults applied (cache and marker directories left out).
	h.out.Reset()
	if code := h.run("list"); code != ExitOK || !strings.Contains(h.out.String(), "docs-") {
		t.Fatalf("list: %s", h.out.String())
	}
	if !strings.Contains(h.out.String(), "docs") || !strings.Contains(h.out.String(), "usb") || !strings.Contains(h.out.String(), "skipped") {
		t.Fatalf("health strip beneath the list: %s", h.out.String())
	}
	h.out.Reset()
	rel := strings.TrimPrefix(e.src, "/") + "/docs"
	if code := h.run("ls", "-t", rel); code != ExitOK || !strings.Contains(h.out.String(), "a.txt") || !strings.Contains(h.out.String(), "x.txt") {
		t.Fatalf("ls: %s", h.out.String())
	}
	for _, left := range []string{"skip.txt", "secret.txt"} {
		if strings.Contains(h.out.String(), left) {
			t.Errorf("%s must be excluded by the job defaults", left)
		}
	}
	// status, human and JSON.
	h.out.Reset()
	if code := h.run("status"); code != ExitOK || !strings.Contains(h.out.String(), "last success") {
		t.Fatalf("status: %s", h.out.String())
	}
	h.out.Reset()
	if code := h.run("--json", "status"); code != ExitOK {
		t.Fatal(h.err.String())
	}
	var doc struct {
		Jobs []struct {
			Job, Result string
			Bytes       int64
		} `json:"jobs"`
	}
	if err := json.Unmarshal(h.out.Bytes(), &doc); err != nil || len(doc.Jobs) != 2 || doc.Jobs[0].Job != "docs" || doc.Jobs[0].Result != "ok" || doc.Jobs[0].Bytes == 0 {
		t.Fatalf("status json: %v\n%s", err, h.out.String())
	}
	// JSON run of one job: all nine stages reported, exit 0.
	h.out.Reset()
	if code := h.run("--json", "run", "--job", "docs"); code != ExitOK {
		t.Fatalf("json run: %d %s %s", code, h.out.String(), h.err.String())
	}
	var rd struct {
		Busy     bool `json:"busy"`
		ExitCode int  `json:"exit_code"`
		Jobs     []struct{ Job, Result string }
		Stages   []struct{ Stage, Status string }
	}
	if err := json.Unmarshal(h.out.Bytes(), &rd); err != nil || rd.ExitCode != 0 || len(rd.Jobs) != 1 || len(rd.Stages) != 9 {
		t.Fatalf("run json: %v %+v\n%s", err, rd, h.out.String())
	}
	for _, s := range rd.Stages {
		if s.Status == policy.StageFailed {
			t.Errorf("stage failed: %+v", s)
		}
	}
}

func TestRunJobsErrors(t *testing.T) {
	t.Parallel()
	e := newJobEnv(t)
	h := e.h
	if code := h.run("run", "--job", "nope"); code != ExitConfig || !strings.Contains(h.err.String(), `unknown job "nope"`) {
		t.Fatalf("unknown job: %d %s", code, h.err.String())
	}
	if code := h.run("run", "--job", "docs", e.src); code != ExitConfig {
		t.Fatalf("job with paths: %d", code)
	}
	if code := h.run("run", "--name", "x"); code != ExitConfig {
		t.Fatalf("name without paths: %d", code)
	}
	e.cfg.Jobs = nil
	h.err.Reset()
	if code := h.run("run"); code != ExitConfig || !strings.Contains(h.err.String(), "no jobs configured") {
		t.Fatalf("no jobs: %d %s", code, h.err.String())
	}
	// Repository from flags only: no jobs exist.
	h2 := newHarness(map[string]string{"STRATA_REPO": "r"})
	if code := h2.run("run"); code != ExitConfig || !strings.Contains(h2.err.String(), "no jobs configured") {
		t.Fatalf("flags only: %d %s", code, h2.err.String())
	}
	if code := h.run("status", "x"); code != ExitConfig {
		t.Fatalf("status args: %d", code)
	}
	h.out.Reset()
	if code := h.run("status"); code != ExitOK || !strings.Contains(h.out.String(), "no job has run yet") {
		t.Fatalf("empty status: %s", h.out.String())
	}
}

func TestRunJobsBusyAndUnreachableAndWake(t *testing.T) {
	t.Parallel()
	e := newJobEnv(t)
	h := e.h
	e.cfg.Jobs = e.cfg.Jobs[:1]
	// Another run holds the lock: exit cleanly, do nothing.
	unlock, ok, err := policy.FileLock(h.app.LockPath())
	if err != nil || !ok {
		t.Fatal(err)
	}
	if code := h.run("run"); code != ExitOK || !strings.Contains(h.out.String(), "another strata run is active") {
		t.Fatalf("busy: %d %s", code, h.out.String())
	}
	h.out.Reset()
	if code := h.run("--json", "run"); code != ExitOK || !strings.Contains(h.out.String(), `"busy": true`) {
		t.Fatalf("busy json: %s", h.out.String())
	}
	unlock()

	// Remote destination that never answers and cannot be woken: exit 2, actionable.
	e.cfg.Destination = config.Destination{Host: "nas.lan", User: "u", RepoPath: "repo", WakeTimeout: 20 * time.Second}
	h.app.Dial = func(context.Context, string) error { return errors.New("connection refused") }
	h.err.Reset()
	if code := h.run("run"); code != ExitUnreachable || !strings.Contains(h.err.String(), "hardware address") || !strings.Contains(h.err.String(), "hint:") {
		t.Fatalf("unreachable: %d %s", code, h.err.String())
	}
	// With a hardware address and a relay the wake goes through the relay, then the server answers.
	e.cfg.Destination.HardwareAddr, e.cfg.Destination.WakeRelay, e.cfg.Destination.Broadcast = "aa:bb:cc:dd:ee:ff", "pi.lan", "192.168.1.255"
	probes := 0
	h.app.Dial = func(_ context.Context, addr string) error {
		probes++
		if addr != "nas.lan:22" {
			t.Errorf("probe address %q", addr)
		}
		if probes < 3 {
			return errors.New("asleep")
		}
		return errors.New("up now, but the repository is not really there") // reaches the engine, which then fails
	}
	slept := 0
	h.app.Sleep = func(context.Context, time.Duration) error { slept++; return nil }
	h.app.Now = func() time.Time { return time.Unix(0, 0).Add(time.Duration(slept) * 5 * time.Second) }
	e.ran = nil
	h.err.Reset()
	h.run("run")
	if len(e.ran) != 1 || strings.Join(e.ran[0], " ") != "ssh -o BatchMode=yes -o ConnectTimeout=10 -- pi.lan wakeonlan -i 192.168.1.255 aa:bb:cc:dd:ee:ff" {
		t.Fatalf("relay command: %v", e.ran)
	}
	if !strings.Contains(h.err.String(), "waiting for the destination to wake: 5s") {
		t.Errorf("elapsed wait must be printed: %s", h.err.String())
	}
}

func TestWhereOfAndHelpers(t *testing.T) {
	if whereOf(config.Destination{Dataset: "tank/b"}) != "the destination dataset tank/b" || whereOf(config.Destination{Host: "h"}) != "the destination h" ||
		whereOf(config.Destination{RepoPath: "/r"}) != "the destination volume /r" {
		t.Error("whereOf")
	}
	if err := defaultRunCmd(context.Background(), nil); err == nil {
		t.Error("empty command accepted")
	}
	if err := defaultRunCmd(context.Background(), []string{"false"}); err == nil {
		t.Error("failing command must fail")
	}
	if err := defaultRunCmd(context.Background(), []string{"true"}); err != nil {
		t.Errorf("true: %v", err)
	}
	if err := defaultRunCmd(context.Background(), []string{"sh", "-c", "echo bad thing >&2; exit 3"}); err == nil || !strings.Contains(err.Error(), "bad thing") {
		t.Errorf("stderr excerpt: %v", err)
	}
	if err := sleepFor(context.Background(), time.Millisecond); err != nil {
		t.Error(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepFor(ctx, time.Hour); err == nil {
		t.Error("cancel")
	}
}
