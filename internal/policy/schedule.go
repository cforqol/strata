// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Scheduled runs are system timer units, not a resident daemon (plan 8.5).
// The properties below are fixed by the plan; only the calendar, the random
// delay and the battery threshold are user choices. Changing the schedule
// rewrites the units and never the configuration file.

// Unit names.
const (
	RunUnit    = "strata-run"
	VerifyUnit = "strata-verify"
)

// Schedule describes the timers to install.
type Schedule struct {
	// OnCalendar is a systemd calendar expression ("daily", "*-*-* 02:30").
	OnCalendar string
	// RandomDelay spreads clients out; it must be positive so a fleet of
	// machines never starts at the same second.
	RandomDelay time.Duration
	// MinBattery skips a run below this percentage while on battery; 0 disables.
	MinBattery int
	// Exe is the strata binary; Args are the global flags the unit passes
	// (for example --config PATH).
	Exe  string
	Args []string
	// VerifyCalendar schedules `strata verify --due`; default "daily".
	VerifyCalendar string
}

// Defaults of the schedule.
const (
	DefaultCalendar    = "daily"
	DefaultRandomDelay = 15 * time.Minute
	DefaultMinBattery  = 20
)

var calendarRe = regexp.MustCompile(`^[A-Za-z0-9:*,./ ~-]{1,100}$`)

// ValidateCalendar accepts the characters of systemd calendar expressions and
// nothing that could end a unit line or start a specifier.
func ValidateCalendar(expr string) error {
	if !calendarRe.MatchString(expr) || strings.TrimSpace(expr) != expr {
		return fmt.Errorf("calendar %q is not valid: use daily, weekly, hourly, or something like \"*-*-* 02:30\" or \"Mon *-*-* 03:00\"", expr)
	}
	return nil
}

// WithDefaults fills unset fields.
func (s Schedule) WithDefaults() Schedule {
	if s.OnCalendar == "" {
		s.OnCalendar = DefaultCalendar
	}
	if s.VerifyCalendar == "" {
		s.VerifyCalendar = "daily"
	}
	if s.RandomDelay == 0 {
		s.RandomDelay = DefaultRandomDelay
	}
	return s
}

// Validate reports a schedule that cannot be installed.
func (s Schedule) Validate() error {
	s = s.WithDefaults()
	if err := ValidateCalendar(s.OnCalendar); err != nil {
		return err
	}
	if err := ValidateCalendar(s.VerifyCalendar); err != nil {
		return err
	}
	if s.RandomDelay < time.Second || s.RandomDelay > 24*time.Hour {
		return errors.New("the random delay must be between 1 second and 24 hours (it keeps clients from running at the same moment)")
	}
	if s.MinBattery < 0 || s.MinBattery > 100 {
		return errors.New("the battery threshold is a percentage from 0 to 100")
	}
	if !filepath.IsAbs(s.Exe) {
		return errors.New("the strata executable path must be absolute")
	}
	for _, a := range append([]string{s.Exe}, s.Args...) {
		if strings.ContainsAny(a, "\x00\n\r") {
			return errors.New("arguments may not contain control characters")
		}
	}
	return nil
}

// quoteExec quotes one word of an ExecStart line: systemd splits on
// whitespace and honours quotes, and treats % and $ specially.
func quoteExec(w string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$")
	return `"` + r.Replace(w) + `"`
}

func execLine(words ...string) string {
	q := make([]string, len(words))
	for i, w := range words {
		q[i] = quoteExec(w)
	}
	return strings.Join(q, " ")
}

func span(d time.Duration) string { return strconv.Itoa(int(d.Seconds())) + "s" }

// Units renders the four unit files by name. Both services run niced in the
// idle I/O class after the network is online; runs missed while the machine
// was off fire at next boot (Persistent).
func (s Schedule) Units() (map[string]string, error) {
	if err := s.Validate(); err != nil {
		return nil, err
	}
	s = s.WithDefaults()
	service := func(desc string, verb []string, battery bool) string {
		var b strings.Builder
		// A user manager has no network-online.target, so no ordering is stated: the run
		// itself probes the destination and a missed run fires again (Persistent).
		b.WriteString("[Unit]\nDescription=" + desc + "\n\n[Service]\nType=oneshot\n")
		b.WriteString("Nice=19\nIOSchedulingClass=idle\nCPUSchedulingPolicy=idle\n")
		if battery && s.MinBattery > 0 {
			// ExecCondition: exit status 1-254 skips the run without marking the unit failed.
			b.WriteString("ExecCondition=" + execLine(append(append([]string{s.Exe}, s.Args...), "schedule", "check", "--min-battery", strconv.Itoa(s.MinBattery))...) + "\n")
		}
		b.WriteString("ExecStart=" + execLine(append(append([]string{s.Exe}, s.Args...), verb...)...) + "\n")
		return b.String()
	}
	timer := func(desc, cal string) string {
		return "[Unit]\nDescription=" + desc + "\n\n[Timer]\nOnCalendar=" + cal + "\nPersistent=true\nRandomizedDelaySec=" + span(s.RandomDelay) +
			"\n\n[Install]\nWantedBy=timers.target\n"
	}
	return map[string]string{
		RunUnit + ".service":    service("strata backup run", []string{"run"}, true),
		RunUnit + ".timer":      timer("strata backup schedule", s.OnCalendar),
		VerifyUnit + ".service": service("strata verification", []string{"verify", "--due"}, false),
		VerifyUnit + ".timer":   timer("strata verification schedule", s.VerifyCalendar),
	}, nil
}

// WriteUnits writes the unit files into dir (created if needed) atomically
// per file and returns the file names written.
func WriteUnits(dir string, units map[string]string) ([]string, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	var names []string
	for _, name := range []string{RunUnit + ".service", RunUnit + ".timer", VerifyUnit + ".service", VerifyUnit + ".timer"} {
		body, ok := units[name]
		if !ok {
			continue
		}
		tmp, err := os.CreateTemp(dir, ".unit-*")
		if err != nil {
			return names, err
		}
		if _, err := tmp.WriteString(body); err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
			return names, err
		}
		if err := tmp.Close(); err != nil {
			_ = os.Remove(tmp.Name())
			return names, err
		}
		if err := os.Chmod(tmp.Name(), 0o644); err != nil { // #nosec G302 -- unit files are meant to be world readable
			_ = os.Remove(tmp.Name())
			return names, err
		}
		if err := os.Rename(tmp.Name(), filepath.Join(dir, name)); err != nil {
			_ = os.Remove(tmp.Name())
			return names, err
		}
		names = append(names, name)
	}
	return names, nil
}

// Supply is one entry of the kernel's power-supply list.
type Supply struct {
	Type     string // "Battery", "Mains", ...
	Status   string // "Discharging", "Charging", "Full", ...
	Capacity int    // percent
}

// ReadSupplies reads the power supplies under root (the kernel's power_supply
// directory); a missing directory means a machine without batteries.
func ReadSupplies(root string) []Supply {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []Supply
	for _, e := range entries {
		read := func(f string) string {
			b, err := os.ReadFile(filepath.Join(root, e.Name(), f)) // #nosec G304 -- fixed kernel directory plus a fixed file name
			if err != nil {
				return ""
			}
			return strings.TrimSpace(string(b))
		}
		c, _ := strconv.Atoi(read("capacity"))
		out = append(out, Supply{Type: read("type"), Status: read("status"), Capacity: c})
	}
	return out
}

// BatteryAllows decides whether a scheduled run may start (plan 8.5: a laptop
// on 5% must not start a backup). Only a battery that is discharging below
// the threshold blocks; desktops, chargers and full batteries never do.
func BatteryAllows(supplies []Supply, min int) (ok bool, reason string) {
	if min <= 0 {
		return true, ""
	}
	for _, s := range supplies {
		if s.Type == "Battery" && s.Status == "Discharging" && s.Capacity < min {
			return false, fmt.Sprintf("the battery is at %d%% and discharging, below the %d%% threshold", s.Capacity, min)
		}
	}
	return true, ""
}
