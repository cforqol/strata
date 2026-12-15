// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testEnv(t *testing.T) Env {
	t.Helper()
	home := t.TempDir()
	return Env{Home: home, Getenv: func(k string) string {
		if k == "XDG_STATE_HOME" {
			return filepath.Join(home, "state")
		}
		return ""
	}}
}

const full = `# my config
[destination]
host = "nas.lan"
user = "borg"
port = 2222
repo_path = "backups/laptop"
passphrase_file = "~/.strata-pass"
hardware_addr = "aa:bb:cc:dd:ee:ff"
broadcast = "192.168.1.255"
wake_timeout = "3m"
wake_relay = "pi.lan"
dataset = "tank/backups"
safety_snapshot_retention = "45d"

[index]
path = "~/idx.sqlite"
auto_update = false

[[job]]
name = "home"
paths = ["~/Documents", "/etc"]
exclude = ["*.tmp"]
retention = "daily=14  weekly=8"
compression = "zstd,5"
pre_hook = ["sync"]
post_hook = ["notify-send", "done"]

[[job]]
name = "photos"
paths = ["~/Pictures"]
`

func TestParseFull(t *testing.T) {
	env := testEnv(t)
	c, err := Parse([]byte(full), "config.toml", env)
	if err != nil {
		t.Fatal(err)
	}
	d := c.Destination
	if d.Host != "nas.lan" || d.Port != 2222 || d.PassphraseFile != filepath.Join(env.Home, ".strata-pass") ||
		d.WakeTimeout != 3*time.Minute || d.SafetyRetention != 45*24*time.Hour || d.Dataset != "tank/backups" {
		t.Fatalf("%+v", d)
	}
	if d.RepoURL() != "ssh://borg@nas.lan:2222/./backups/laptop" {
		t.Fatalf("url %q", d.RepoURL())
	}
	if c.Index.Path != filepath.Join(env.Home, "idx.sqlite") || c.Index.AutoUpdate {
		t.Fatalf("%+v", c.Index)
	}
	if len(c.Jobs) != 2 || c.Jobs[0].Paths[0] != filepath.Join(env.Home, "Documents") || c.Jobs[0].Retention != "daily=14 weekly=8" ||
		c.Jobs[0].Compression != "zstd,5" || c.Jobs[0].PostHook[0] != "notify-send" {
		t.Fatalf("%+v", c.Jobs[0])
	}
	if got := c.Jobs[0].Exclude; got[len(got)-1] != "*.tmp" || len(got) != len(DefaultExcludes)+1 {
		t.Fatalf("exclusions must extend the defaults: %v", got)
	}
	p := c.Jobs[1]
	if p.Retention != DefaultRetention || p.Compression != DefaultCompression {
		t.Fatalf("defaults: %+v", p)
	}
	if !strings.Contains(c.String(), "2 jobs") {
		t.Fatal(c.String())
	}
}

func TestMinimalLocalAndDefaults(t *testing.T) {
	env := testEnv(t)
	c, err := Parse([]byte("[destination]\nrepo_path = \"~/borg\"\n"), "c.toml", env)
	if err != nil {
		t.Fatal(err)
	}
	if c.Destination.RepoURL() != filepath.Join(env.Home, "borg") || c.Destination.WakeTimeout != 180*time.Second ||
		c.Destination.SafetyRetention != 30*24*time.Hour || !c.Index.AutoUpdate ||
		c.Index.Path != filepath.Join(env.Home, "state", "strata", "index.sqlite") || len(c.Jobs) != 0 {
		t.Fatalf("%+v", c)
	}
}

func TestRepoURLForms(t *testing.T) {
	for _, tc := range []struct {
		d    Destination
		want string
	}{
		{Destination{Host: "h", User: "u", RepoPath: "/abs/r"}, "ssh://u@h/abs/r"},
		{Destination{Host: "h", User: "u", RepoPath: "rel"}, "ssh://u@h/./rel"},
		{Destination{Host: "fe80::1", User: "u", RepoPath: "/r"}, "ssh://u@[fe80::1]/r"},
		{Destination{Host: "h", User: "u", Port: 22, RepoPath: "/r"}, "ssh://u@h:22/r"},
		{Destination{RepoPath: "/local"}, "/local"},
	} {
		if tc.d.RepoURL() != tc.want {
			t.Errorf("%+v: %q want %q", tc.d, tc.d.RepoURL(), tc.want)
		}
	}
}

func TestErrorsCarryExactLines(t *testing.T) {
	env := testEnv(t)
	dest := "[destination]\nrepo_path = \"/r\"\n"
	cases := []struct {
		name, src string
		line      int
		want      string
	}{
		{"duplicate key", "[destination]\nrepo_path = \"/a\"\nrepo_path = \"/b\"\n", 3, "already"},
		{"norway: string where bool", dest + "[index]\nauto_update = \"yes\"\n", 4, ""},
		{"number as string", dest + "port = \"22\"\n", 3, ""},
		{"unknown key", dest + "bogus = 1\n", 3, "unknown key"},
		{"unknown table", dest + "[nope]\nx = 1\n", 3, "unknown key"},
		{"syntax", "[destination\nrepo_path = \"/r\"\n", 1, ""},
		{"no destination", "[index]\nauto_update = true\n", 1, "[destination]"},
		{"no repo_path", "[destination]\nhost = \"h\"\nuser = \"u\"\n", 1, "repo_path"},
		{"bad host", "[destination]\nhost = \"-oProxyCommand=x\"\nuser = \"u\"\nrepo_path = \"/r\"\n", 2, "host"},
		{"host without user", "[destination]\nhost = \"h\"\nrepo_path = \"/r\"\n", 2, "user is required"},
		{"user without host", "[destination]\nuser = \"u\"\nrepo_path = \"/r\"\n", 2, "neither"},
		{"bad user", "[destination]\nhost = \"h\"\nuser = \"-x\"\nrepo_path = \"/r\"\n", 3, "account name"},
		{"port range", "[destination]\nhost = \"h\"\nuser = \"u\"\nport = 70000\nrepo_path = \"/r\"\n", 4, "port"},
		{"relative local repo", "[destination]\nrepo_path = \"rel\"\n", 2, "absolute"},
		{"newline in repo", "[destination]\nrepo_path = \"a\\nb\"\n", 2, "control"},
		{"both passphrases", dest + "passphrase_file = \"/p\"\npassphrase_command = [\"x\"]\n", 4, "not both"},
		{"relative passphrase file", dest + "passphrase_file = \"p\"\n", 3, "absolute"},
		{"empty passphrase command", dest + "passphrase_command = []\n", 3, "non-empty"},
		{"bad mac", dest + "hardware_addr = \"zz\"\n", 3, "MAC"},
		{"bad broadcast", dest + "broadcast = \"nope\"\n", 3, "IP"},
		{"bad wake timeout", dest + "wake_timeout = \"soon\"\n", 3, "wake_timeout"},
		{"huge wake timeout", dest + "wake_timeout = \"48h\"\n", 3, "24h"},
		{"bad relay", dest + "wake_relay = \"a b\"\n", 3, "wake_relay"},
		{"bad dataset", dest + "dataset = \"a/../b\"\n", 3, "dataset"},
		{"zero safety retention", dest + "safety_snapshot_retention = \"0d\"\n", 3, "positive"},
		{"relative index", dest + "[index]\npath = \"idx\"\n", 4, "absolute"},
		{"job without name", dest + "[[job]]\npaths = [\"/x\"]\n", 3, "name"},
		{"job bad name", dest + "[[job]]\nname = \"Bad Name\"\npaths = [\"/x\"]\n", 4, "name"},
		{"job without paths", dest + "[[job]]\nname = \"a\"\n", 3, "at least one path"},
		{"relative job path", dest + "[[job]]\nname = \"a\"\npaths = [\"rel\"]\n", 5, "absolute"},
		{"~user path", dest + "[[job]]\nname = \"a\"\npaths = [\"~bob/x\"]\n", 5, "absolute"},
		{"empty exclude", dest + "[[job]]\nname = \"a\"\npaths = [\"/x\"]\nexclude = [\"\"]\n", 6, "non-empty"},
		{"bad retention", dest + "[[job]]\nname = \"a\"\npaths = [\"/x\"]\nretention = \"forever\"\n", 6, "retention"},
		{"bad compression", dest + "[[job]]\nname = \"a\"\npaths = [\"/x\"]\ncompression = \"rar\"\n", 6, "compression"},
		{"shell string hook", dest + "[[job]]\nname = \"a\"\npaths = [\"/x\"]\npre_hook = []\n", 6, "pre_hook"},
		{"duplicate job", dest + "[[job]]\nname = \"a\"\npaths = [\"/x\"]\n[[job]]\nname = \"a\"\npaths = [\"/y\"]\n", 7, "duplicate job"},
	}
	for _, tc := range cases {
		_, err := Parse([]byte(tc.src), "cfg.toml", env)
		var ce *Error
		if !errors.As(err, &ce) || !errors.Is(err, ErrConfig) {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if ce.Line != tc.line || ce.File != "cfg.toml" || !strings.HasPrefix(err.Error(), "cfg.toml:") ||
			(tc.want != "" && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: got line %d %q, want line %d containing %q", tc.name, ce.Line, err.Error(), tc.line, tc.want)
		}
	}
}

func TestLoadAndOverlay(t *testing.T) {
	env := testEnv(t)
	path := filepath.Join(env.Home, "config.toml")
	write := func(p, s string) {
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(path, full)
	c, err := Load(path, env)
	if err != nil || len(c.Jobs[0].Paths) != 2 {
		t.Fatalf("no overlay yet: %v", err)
	}
	write(env.OverlayPath(), "[[job]]\nname = \"home\"\ninclude = [\"~/New\", \"/etc\"]\nexclude = [\"*.bak\", \"*.tmp\"]\n")
	c, err = Load(path, env)
	if err != nil {
		t.Fatal(err)
	}
	j := c.Jobs[0]
	if len(j.Paths) != 3 || j.Paths[2] != filepath.Join(env.Home, "New") || j.Exclude[len(j.Exclude)-1] != "*.bak" {
		t.Fatalf("overlay must be additive and de-duplicated: %+v", j)
	}
	for name, src := range map[string]string{
		"unknown job":   "[[job]]\nname = \"ghost\"\n",
		"no name":       "[[job]]\ninclude = [\"/x\"]\n",
		"relative incl": "[[job]]\nname = \"home\"\ninclude = [\"x\"]\n",
		"empty excl":    "[[job]]\nname = \"home\"\nexclude = [\"\"]\n",
		"unknown key":   "[[job]]\nname = \"home\"\nremove = [\"/etc\"]\n",
	} {
		write(env.OverlayPath(), src)
		_, err := Load(path, env)
		var ce *Error
		if !errors.As(err, &ce) || ce.File != env.OverlayPath() || ce.Line == 0 {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A directory in place of the overlay is a read error, not a silent skip.
	if err := os.Remove(env.OverlayPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(env.OverlayPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, env); !errors.Is(err, ErrConfig) {
		t.Errorf("unreadable overlay: %v", err)
	}
}

func TestLoadFailures(t *testing.T) {
	env := testEnv(t)
	if _, err := Load(filepath.Join(env.Home, "absent.toml"), env); !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), "absent.toml") {
		t.Errorf("missing file: %v", err)
	}
	big := filepath.Join(env.Home, "big.toml")
	if err := os.WriteFile(big, []byte(strings.Repeat("#", maxFileSize+10)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(big, env); !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), "larger") {
		t.Errorf("oversize: %v", err)
	}
	bad := filepath.Join(env.Home, "bad.toml")
	if err := os.WriteFile(bad, []byte("[destination]\nrepo_path = \"/r\"\nrepo_path = \"/s\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(bad, env)
	var ce *Error
	if !errors.As(err, &ce) || ce.Line != 3 {
		t.Errorf("duplicate key through Load: %v", err)
	}
}

func TestPathsAndExpansion(t *testing.T) {
	e := Env{Home: "/home/u", Getenv: func(string) string { return "" }}
	if e.DefaultConfigPath() != "/home/u/.config/strata/config.toml" || e.OverlayPath() != "/home/u/.local/state/strata/overlay.toml" ||
		e.DefaultIndexPath() != "/home/u/.local/state/strata/index.sqlite" {
		t.Fatalf("%s %s %s", e.DefaultConfigPath(), e.OverlayPath(), e.DefaultIndexPath())
	}
	x := Env{Home: "/home/u", Getenv: func(k string) string {
		return map[string]string{"XDG_CONFIG_HOME": "/xdg/c", "XDG_STATE_HOME": "relative-ignored"}[k]
	}}
	if x.DefaultConfigPath() != "/xdg/c/strata/config.toml" || x.OverlayPath() != "/home/u/.local/state/strata/overlay.toml" {
		t.Fatalf("%s %s", x.DefaultConfigPath(), x.OverlayPath())
	}
	for in, want := range map[string]string{"~": "/home/u", "~/a/b": "/home/u/a/b", "/abs": "/abs", "rel": "rel"} {
		if got, err := ExpandHome(in, "/home/u"); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	if _, err := ExpandHome("~bob/x", "/home/u"); err == nil {
		t.Error("~user accepted")
	}
	if DefaultEnv().Getenv == nil {
		t.Error("DefaultEnv has no Getenv")
	}
}

func TestParseSpan(t *testing.T) {
	for in, want := range map[string]time.Duration{"30d": 720 * time.Hour, "0d": 0, "90s": 90 * time.Second, "2h": 2 * time.Hour} {
		if got, err := ParseSpan(in); err != nil || got != want {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}
	for _, in := range []string{"", "d", "-1d", "xd", "-5s", "forever", "99999999d"} {
		if _, err := ParseSpan(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestFindKeyLine(t *testing.T) {
	src := []byte("# c\n[a]\nx = 1\n[[job]]  # first\nname = \"1\"\n[[job]]\nname = \"2\"\n  paths = []\n")
	for _, tc := range []struct {
		table string
		occ   int
		key   string
		want  int
	}{{"a", 0, "x", 3}, {"job", 0, "name", 5}, {"job", 1, "name", 7}, {"job", 1, "paths", 8}, {"job", 1, "missing", 6}, {"nope", 0, "x", 1}} {
		if got := findKeyLine(src, tc.table, tc.occ, tc.key); got != tc.want {
			t.Errorf("%+v: %d", tc, got)
		}
	}
}
