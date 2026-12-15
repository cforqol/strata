// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cforqol/strata/internal/config"
)

type schedEnv struct {
	h    *harness
	dir  string
	ran  [][]string
	fail string // systemctl subcommand that fails
}

func newSchedEnv(t *testing.T) *schedEnv {
	t.Helper()
	e := &schedEnv{h: newHarness(map[string]string{}), dir: filepath.Join(t.TempDir(), "systemd", "user")}
	e.h.app.LoadConfig = func(p string) (*config.Config, error) {
		return &config.Config{Source: "/home/u/.config/strata/config.toml", Jobs: []config.Job{{Name: "home", Paths: []string{"/home/u"}}}}, nil
	}
	e.h.app.UnitDir = func() string { return e.dir }
	e.h.app.Exe = func() (string, error) { return "/usr/local/bin/strata", nil }
	e.h.app.RunCmd = func(_ context.Context, argv []string) error {
		e.ran = append(e.ran, argv)
		if e.fail != "" && len(argv) > 2 && argv[2] == e.fail {
			return errors.New("Failed to connect to bus")
		}
		return nil
	}
	return e
}

func TestScheduleInstallShowRemove(t *testing.T) {
	e := newSchedEnv(t)
	h := e.h
	if code := h.run("schedule", "install", "--calendar", "*-*-* 02:30", "--delay", "10m", "--min-battery", "30"); code != ExitOK {
		t.Fatalf("install: %d %s", code, h.err.String())
	}
	for _, n := range []string{"strata-run.service", "strata-run.timer", "strata-verify.service", "strata-verify.timer"} {
		if _, err := os.Stat(filepath.Join(e.dir, n)); err != nil {
			t.Errorf("%s not written", n)
		}
	}
	svc, _ := os.ReadFile(filepath.Join(e.dir, "strata-run.service"))
	if !strings.Contains(string(svc), `"/usr/local/bin/strata" "--config" "/home/u/.config/strata/config.toml" "run"`) || !strings.Contains(string(svc), `"--min-battery" "30"`) {
		t.Errorf("service:\n%s", svc)
	}
	var steps []string
	for _, r := range e.ran {
		steps = append(steps, strings.Join(r, " "))
	}
	if got := strings.Join(steps, "|"); got != "systemctl --user daemon-reload|systemctl --user enable --now strata-run.timer strata-verify.timer" {
		t.Fatalf("systemctl calls: %s", got)
	}
	if !strings.Contains(h.out.String(), "*-*-* 02:30") {
		t.Errorf("summary: %s", h.out.String())
	}
	h.out.Reset()
	if code := h.run("schedule", "show"); code != ExitOK || !strings.Contains(h.out.String(), "*-*-* 02:30") || !strings.Contains(h.out.String(), "600s") || !strings.Contains(h.out.String(), "battery") {
		t.Fatalf("show: %s", h.out.String())
	}
	h.out.Reset()
	if code := h.run("--json", "schedule", "show"); code != ExitOK || !strings.Contains(h.out.String(), `"installed": true`) || !strings.Contains(h.out.String(), `"battery_condition": true`) {
		t.Fatalf("show json: %s", h.out.String())
	}
	e.ran = nil
	h.out.Reset()
	if code := h.run("schedule", "remove"); code != ExitOK || !strings.Contains(h.out.String(), "removed") {
		t.Fatalf("remove: %s %s", h.out.String(), h.err.String())
	}
	if entries, _ := os.ReadDir(e.dir); len(entries) != 0 {
		t.Errorf("units left: %v", entries)
	}
	if len(e.ran) != 2 || e.ran[0][2] != "disable" {
		t.Errorf("remove must disable the timers first: %v", e.ran)
	}
	h.out.Reset()
	if code := h.run("schedule", "remove"); code != ExitOK || !strings.Contains(h.out.String(), "no schedule was installed") {
		t.Fatalf("second remove: %s", h.out.String())
	}
	h.out.Reset()
	if code := h.run("schedule", "show"); code != ExitOK || !strings.Contains(h.out.String(), "no schedule is installed") {
		t.Fatalf("show after remove: %s", h.out.String())
	}
}

func TestScheduleInstallNeverTouchesTheConfiguration(t *testing.T) {
	e := newSchedEnv(t)
	cfgDir := t.TempDir()
	cfg := filepath.Join(cfgDir, "config.toml")
	if err := os.WriteFile(cfg, []byte("# untouched\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.h.app.LoadConfig = func(string) (*config.Config, error) {
		return &config.Config{Source: cfg, Jobs: []config.Job{{Name: "a", Paths: []string{"/a"}}}}, nil
	}
	if code := e.h.run("--config", cfg, "schedule", "install", "--no-enable"); code != ExitOK {
		t.Fatalf("install: %d %s", code, e.h.err.String())
	}
	if b, _ := os.ReadFile(cfg); string(b) != "# untouched\n" {
		t.Errorf("the configuration was rewritten: %q", b)
	}
	if len(e.ran) != 0 || !strings.Contains(e.h.out.String(), "not enabled; run: systemctl --user") {
		t.Errorf("--no-enable must not call systemctl: %v / %s", e.ran, e.h.out.String())
	}
}

func TestScheduleInstallErrors(t *testing.T) {
	e := newSchedEnv(t)
	h := e.h
	for name, args := range map[string][]string{
		"bad calendar": {"schedule", "install", "--calendar", "daily\nX=y"},
		"zero delay":   {"schedule", "install", "--delay", "0s"},
		"unknown flag": {"schedule", "install", "--wat"},
		"extra arg":    {"schedule", "install", "x"},
		"no verb":      {"schedule"},
		"bad verb":     {"schedule", "frobnicate"},
		"show args":    {"schedule", "show", "x"},
		"remove args":  {"schedule", "remove", "x"},
	} {
		if code := h.run(args...); code != ExitConfig {
			t.Errorf("%s: code %d", name, code)
		}
	}
	e.fail = "enable"
	if code := h.run("schedule", "install"); code != ExitRepo || !strings.Contains(h.err.String(), "unit files are written") {
		t.Fatalf("systemctl failure: %d %s", code, h.err.String())
	}
	h.app.LoadConfig = func(string) (*config.Config, error) { return &config.Config{}, nil }
	h.err.Reset()
	if code := h.run("schedule", "install"); code != ExitConfig || !strings.Contains(h.err.String(), "no jobs") {
		t.Fatalf("no jobs: %d %s", code, h.err.String())
	}
	h.app.LoadConfig = func(p string) (*config.Config, error) {
		return nil, &config.Error{File: p, Msg: "cannot read configuration", Err: os.ErrNotExist}
	}
	if code := h.run("schedule", "install"); code != ExitConfig {
		t.Fatalf("missing config: %d", code)
	}
}

func TestScheduleCheckBattery(t *testing.T) {
	e := newSchedEnv(t)
	h := e.h
	root := t.TempDir()
	h.app.PowerDir = func() string { return root }
	if code := h.run("schedule", "check"); code != ExitOK {
		t.Fatalf("no battery: %d", code)
	}
	bat := filepath.Join(root, "BAT0")
	if err := os.MkdirAll(bat, 0o750); err != nil {
		t.Fatal(err)
	}
	for f, v := range map[string]string{"type": "Battery", "status": "Discharging", "capacity": "5"} {
		if err := os.WriteFile(filepath.Join(bat, f), []byte(v+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if code := h.run("schedule", "check", "--min-battery", "20"); code != ExitPartial || !strings.Contains(h.err.String(), "skipping this run") {
		t.Fatalf("low battery: %d %s", code, h.err.String())
	}
	if code := h.run("schedule", "check", "--min-battery", "3"); code != ExitOK {
		t.Fatalf("above threshold: %d", code)
	}
	if code := h.run("schedule", "check", "x"); code != ExitConfig {
		t.Fatalf("args: %d", code)
	}
}
