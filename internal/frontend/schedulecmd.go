// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cforqol/strata/internal/policy"
)

const scheduleUsage = `usage: strata schedule install [--calendar EXPR] [--delay DURATION] [--min-battery PCT] [--verify-calendar EXPR] [--no-enable]
       strata schedule show
       strata schedule remove
       strata schedule check [--min-battery PCT]

Scheduled runs are systemd user timer units (no daemon). Install writes four unit files and enables
the timers; it never rewrites your configuration. Defaults: daily, up to 15m random delay, skip below 20% battery.
`

// scheduleCmd is `strata schedule`. It needs no repository, only the
// configuration (to know which file the units must pass back to strata).
func (a *App) scheduleCmd(ctx context.Context, cfgPath string, args []string) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(a.Err, scheduleUsage)
		return ExitConfig
	}
	switch args[0] {
	case "install":
		return a.scheduleInstall(ctx, cfgPath, args[1:])
	case "show":
		return a.scheduleShow(args[1:])
	case "remove":
		return a.scheduleRemove(ctx, args[1:])
	case "check":
		return a.scheduleCheck(args[1:])
	}
	_, _ = fmt.Fprint(a.Err, scheduleUsage)
	return ExitConfig
}

func (a *App) unitDir() string {
	if a.UnitDir != nil {
		return a.UnitDir()
	}
	return ""
}

func (a *App) sysctl(ctx context.Context, args ...string) error {
	run := a.RunCmd
	if run == nil {
		run = defaultRunCmd
	}
	return run(ctx, append([]string{"systemctl", "--user"}, args...))
}

func (a *App) scheduleInstall(ctx context.Context, cfgPath string, args []string) int {
	fs := flag.NewFlagSet("schedule install", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	fs.Usage = func() {}
	cal := fs.String("calendar", policy.DefaultCalendar, "")
	vcal := fs.String("verify-calendar", "daily", "")
	delay := fs.Duration("delay", policy.DefaultRandomDelay, "")
	minBat := fs.Int("min-battery", policy.DefaultMinBattery, "")
	noEnable := fs.Bool("no-enable", false, "")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		_, _ = fmt.Fprint(a.Err, scheduleUsage)
		return ExitConfig
	}
	if *delay < time.Second {
		a.fail(errors.New("the random delay must be at least one second: it keeps clients from starting at the same moment"))
		return ExitConfig
	}
	cfg, err := a.LoadConfig(cfgPath)
	if err != nil {
		return a.failCode(err)
	}
	if len(cfg.Jobs) == 0 {
		a.fail(errors.New("nothing to schedule: the configuration defines no jobs"))
		return ExitConfig
	}
	exe := ""
	if a.Exe != nil {
		exe, err = a.Exe()
		if err != nil {
			a.fail(fmt.Errorf("cannot locate the strata executable: %w", err))
			return ExitConfig
		}
	}
	abs, err := filepath.Abs(cfg.Source)
	if err != nil || cfg.Source == "" {
		abs, err = filepath.Abs(cfgPath)
	}
	if err != nil {
		a.fail(err)
		return ExitConfig
	}
	sch := policy.Schedule{OnCalendar: *cal, VerifyCalendar: *vcal, RandomDelay: *delay, MinBattery: *minBat, Exe: exe, Args: []string{"--config", abs}}
	units, err := sch.Units()
	if err != nil {
		a.fail(err)
		return ExitConfig
	}
	dir := a.unitDir()
	if dir == "" {
		a.fail(errors.New("cannot determine the systemd user unit directory"))
		return ExitConfig
	}
	written, err := policy.WriteUnits(dir, units)
	if err != nil {
		a.fail(err)
		return ExitRepo
	}
	enabled := false
	if !*noEnable {
		for _, step := range [][]string{{"daemon-reload"}, {"enable", "--now", policy.RunUnit + ".timer", policy.VerifyUnit + ".timer"}} {
			if err := a.sysctl(ctx, step...); err != nil {
				a.fail(fmt.Errorf("the unit files are written to %s but systemctl %s failed: %w", dir, step[0], err))
				return ExitRepo
			}
		}
		enabled = true
	}
	if a.json {
		return a.emitJSON("schedule", map[string]any{"action": "install", "directory": dir, "units": written, "enabled": enabled,
			"calendar": sch.OnCalendar, "random_delay_seconds": sch.RandomDelay.Seconds(), "min_battery": sch.MinBattery})
	}
	_, _ = fmt.Fprintf(a.Out, "wrote %s to %s\n", strings.Join(written, ", "), dir)
	if enabled {
		_, _ = fmt.Fprintf(a.Out, "backups: %s (random delay up to %s, skipped below %d%% battery); verification: %s\n",
			sch.OnCalendar, sch.RandomDelay, sch.MinBattery, sch.VerifyCalendar)
	} else {
		_, _ = fmt.Fprintf(a.Out, "not enabled; run: systemctl --user daemon-reload && systemctl --user enable --now %s.timer %s.timer\n", policy.RunUnit, policy.VerifyUnit)
	}
	return ExitOK
}

// unitValue returns the value of the first "key=" line of a unit file.
func unitValue(body, key string) string {
	for _, l := range strings.Split(body, "\n") {
		if v, ok := strings.CutPrefix(l, key+"="); ok {
			return v
		}
	}
	return ""
}

func (a *App) scheduleShow(args []string) int {
	if len(args) != 0 {
		_, _ = fmt.Fprint(a.Err, scheduleUsage)
		return ExitConfig
	}
	dir := a.unitDir()
	if dir == "" {
		a.fail(errors.New("cannot determine the systemd user unit directory"))
		return ExitConfig
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name)) // #nosec G304 -- fixed unit names inside the user unit directory
		if err != nil {
			return ""
		}
		return string(b)
	}
	run, ver := read(policy.RunUnit+".timer"), read(policy.VerifyUnit+".timer")
	if run == "" && ver == "" {
		if a.json {
			return a.emitJSON("schedule", map[string]any{"action": "show", "installed": false})
		}
		_, _ = fmt.Fprintln(a.Out, "no schedule is installed; run `strata schedule install`")
		return ExitOK
	}
	svc := read(policy.RunUnit + ".service")
	if a.json {
		return a.emitJSON("schedule", map[string]any{"action": "show", "installed": true, "directory": dir,
			"calendar": unitValue(run, "OnCalendar"), "random_delay": unitValue(run, "RandomizedDelaySec"),
			"verify_calendar": unitValue(ver, "OnCalendar"), "persistent": unitValue(run, "Persistent") == "true",
			"battery_condition": unitValue(svc, "ExecCondition") != ""})
	}
	_, _ = fmt.Fprintf(a.Out, "backups      %s  (random delay %s, missed runs fire at next boot)\n", unitValue(run, "OnCalendar"), unitValue(run, "RandomizedDelaySec"))
	_, _ = fmt.Fprintf(a.Out, "verification %s\n", unitValue(ver, "OnCalendar"))
	if c := unitValue(svc, "ExecCondition"); c != "" {
		_, _ = fmt.Fprintf(a.Out, "battery      %s\n", c)
	}
	_, _ = fmt.Fprintf(a.Out, "units in %s\n", dir)
	return ExitOK
}

func (a *App) scheduleRemove(ctx context.Context, args []string) int {
	if len(args) != 0 {
		_, _ = fmt.Fprint(a.Err, scheduleUsage)
		return ExitConfig
	}
	dir := a.unitDir()
	if dir == "" {
		a.fail(errors.New("cannot determine the systemd user unit directory"))
		return ExitConfig
	}
	_ = a.sysctl(ctx, "disable", "--now", policy.RunUnit+".timer", policy.VerifyUnit+".timer") // best effort: it may not be enabled
	removed := []string{}
	for _, n := range []string{policy.RunUnit + ".timer", policy.RunUnit + ".service", policy.VerifyUnit + ".timer", policy.VerifyUnit + ".service"} {
		if err := os.Remove(filepath.Join(dir, n)); err == nil {
			removed = append(removed, n)
		} else if !errors.Is(err, os.ErrNotExist) {
			a.fail(err)
			return ExitRepo
		}
	}
	_ = a.sysctl(ctx, "daemon-reload")
	if a.json {
		return a.emitJSON("schedule", map[string]any{"action": "remove", "removed": removed})
	}
	if len(removed) == 0 {
		_, _ = fmt.Fprintln(a.Out, "no schedule was installed")
		return ExitOK
	}
	_, _ = fmt.Fprintf(a.Out, "removed %s\n", strings.Join(removed, ", "))
	return ExitOK
}

// scheduleCheck is the unit's ExecCondition: exit 0 lets the run start, exit 1
// skips it without marking the unit failed.
func (a *App) scheduleCheck(args []string) int {
	fs := flag.NewFlagSet("schedule check", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	fs.Usage = func() {}
	minBat := fs.Int("min-battery", policy.DefaultMinBattery, "")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		_, _ = fmt.Fprint(a.Err, scheduleUsage)
		return 255 // systemd reads 1-254 as "skip this run": a broken check must fail the unit instead
	}
	dir := "/sys/class/power_supply"
	if a.PowerDir != nil {
		dir = a.PowerDir()
	}
	if ok, why := policy.BatteryAllows(policy.ReadSupplies(dir), *minBat); !ok {
		_, _ = fmt.Fprintf(a.Err, "strata: skipping this run: %s\n", why)
		return ExitPartial
	}
	return ExitOK
}
