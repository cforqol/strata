// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func validSchedule() Schedule {
	return Schedule{Exe: "/usr/bin/strata", Args: []string{"--config", "/home/u/.config/strata/config.toml"}, MinBattery: 20}
}

func TestScheduleUnitsFollowThePlan(t *testing.T) {
	units, err := validSchedule().Units()
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 4 {
		t.Fatalf("units: %v", len(units))
	}
	svc, tm := units["strata-run.service"], units["strata-run.timer"]
	for _, want := range []string{
		"Wants=network-online.target", "After=network-online.target", // waits for the network
		"Type=oneshot", "Nice=19", "IOSchedulingClass=idle", "CPUSchedulingPolicy=idle", // never degrades interactive use
		`ExecStart="/usr/bin/strata" "--config" "/home/u/.config/strata/config.toml" "run"`,
		`ExecCondition="/usr/bin/strata" "--config" "/home/u/.config/strata/config.toml" "schedule" "check" "--min-battery" "20"`,
	} {
		if !strings.Contains(svc, want) {
			t.Errorf("run service lacks %q:\n%s", want, svc)
		}
	}
	for _, want := range []string{"OnCalendar=daily", "Persistent=true", "RandomizedDelaySec=900s", "WantedBy=timers.target"} {
		if !strings.Contains(tm, want) {
			t.Errorf("run timer lacks %q:\n%s", want, tm)
		}
	}
	v := units["strata-verify.service"]
	if !strings.Contains(v, `"verify" "--due"`) || strings.Contains(v, "ExecCondition") {
		t.Errorf("verify service:\n%s", v)
	}
	if !strings.Contains(units["strata-verify.timer"], "OnCalendar=daily") {
		t.Error("verify timer")
	}
	// A battery threshold of 0 removes the condition.
	s := validSchedule()
	s.MinBattery = 0
	u, _ := s.Units()
	if strings.Contains(u["strata-run.service"], "ExecCondition") {
		t.Error("no condition without a threshold")
	}
	// Custom values land in the timer.
	s.OnCalendar, s.RandomDelay = "*-*-* 02:30", 5*time.Minute
	u, _ = s.Units()
	if !strings.Contains(u["strata-run.timer"], "OnCalendar=*-*-* 02:30") || !strings.Contains(u["strata-run.timer"], "RandomizedDelaySec=300s") {
		t.Errorf("custom timer:\n%s", u["strata-run.timer"])
	}
}

func TestScheduleValidation(t *testing.T) {
	bad := map[string]func(*Schedule){
		"newline in calendar":  func(s *Schedule) { s.OnCalendar = "daily\nExecStart=/bin/sh" },
		"specifier":            func(s *Schedule) { s.OnCalendar = "%h" },
		"leading space":        func(s *Schedule) { s.OnCalendar = " daily" },
		"empty-ish verify cal": func(s *Schedule) { s.VerifyCalendar = "a;b" },
		"negative delay":       func(s *Schedule) { s.RandomDelay = -time.Second },
		"huge delay":           func(s *Schedule) { s.RandomDelay = 48 * time.Hour },
		"battery over 100":     func(s *Schedule) { s.MinBattery = 101 },
		"battery negative":     func(s *Schedule) { s.MinBattery = -1 },
		"relative exe":         func(s *Schedule) { s.Exe = "strata" },
		"newline in arg":       func(s *Schedule) { s.Args = []string{"--config", "a\nb"} },
	}
	for name, mod := range bad {
		s := validSchedule()
		mod(&s)
		if _, err := s.Units(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	for _, ok := range []string{"daily", "hourly", "weekly", "Mon *-*-* 03:00", "*-*-* 02:30:00", "*-*-1,15 04:00", "Mon..Fri *-*-* 18:00"} {
		if err := ValidateCalendar(ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
}

func TestExecQuoting(t *testing.T) {
	got := execLine("/opt/my apps/strata", "--config", `/home/u/a "b" $HOME %h\x.toml`)
	want := `"/opt/my apps/strata" "--config" "/home/u/a \"b\" $$HOME %%h\\x.toml"`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestWriteUnitsAtomicAndComplete(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "systemd", "user")
	units, _ := validSchedule().Units()
	names, err := WriteUnits(dir, units)
	if err != nil || len(names) != 4 {
		t.Fatalf("%v %v", names, err)
	}
	for n, body := range units {
		got, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil || string(got) != body {
			t.Errorf("%s: %v", n, err)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".unit-*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
	// Re-writing replaces the files.
	units["strata-run.timer"] = "changed"
	if _, err := WriteUnits(dir, units); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "strata-run.timer")); string(b) != "changed" {
		t.Error("not replaced")
	}
	if _, err := WriteUnits(filepath.Join(dir, "strata-run.timer", "x"), units); err == nil {
		t.Error("unwritable directory must error")
	}
}

func TestBatteryDecisions(t *testing.T) {
	bat := func(status string, pct int) []Supply {
		return []Supply{{Type: "Mains", Status: "", Capacity: 0}, {Type: "Battery", Status: status, Capacity: pct}}
	}
	for name, tc := range map[string]struct {
		s    []Supply
		min  int
		want bool
	}{
		"low and discharging": {bat("Discharging", 5), 20, false},
		"low but charging":    {bat("Charging", 5), 20, true},
		"ok level":            {bat("Discharging", 60), 20, true},
		"exactly at limit":    {bat("Discharging", 20), 20, true},
		"full":                {bat("Full", 100), 20, true},
		"desktop":             {nil, 20, true},
		"disabled":            {bat("Discharging", 1), 0, true},
		"unknown status":      {bat("Unknown", 3), 20, true},
	} {
		ok, why := BatteryAllows(tc.s, tc.min)
		if ok != tc.want || (!ok && !strings.Contains(why, "threshold")) {
			t.Errorf("%s: %v %q", name, ok, why)
		}
	}
}

func TestReadSupplies(t *testing.T) {
	root := t.TempDir()
	write := func(dev, file, body string) {
		if err := os.MkdirAll(filepath.Join(root, dev), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, dev, file), []byte(body+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("BAT0", "type", "Battery")
	write("BAT0", "status", "Discharging")
	write("BAT0", "capacity", "7")
	write("AC", "type", "Mains")
	got := ReadSupplies(root)
	if len(got) != 2 {
		t.Fatalf("%v", got)
	}
	if ok, _ := BatteryAllows(got, 20); ok {
		t.Error("7% discharging must block")
	}
	if ReadSupplies(filepath.Join(root, "nope")) != nil {
		t.Error("a machine without the directory has no supplies")
	}
}
