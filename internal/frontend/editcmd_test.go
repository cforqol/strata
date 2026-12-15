// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cforqol/strata/internal/config"
)

type editEnv struct {
	h       *harness
	overlay string
	cfgFile string
}

func newEditEnv(t *testing.T, jobs ...string) *editEnv {
	t.Helper()
	dir := t.TempDir()
	e := &editEnv{h: newHarness(map[string]string{"HOME": dir}), overlay: filepath.Join(dir, "state", "strata", "overlay.toml"), cfgFile: filepath.Join(dir, "config.toml")}
	src := "[destination]\nrepo_path = \"/r\"\n"
	for _, j := range jobs {
		src += "[[job]]\nname = \"" + j + "\"\npaths = [\"/data\"]\nexclude = [\"*.tmp\"]\n"
	}
	if err := os.WriteFile(e.cfgFile, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	env := config.Env{Home: dir, Getenv: func(k string) string {
		if k == "XDG_STATE_HOME" {
			return filepath.Join(dir, "state")
		}
		return ""
	}}
	e.h.app.OverlayPath = func() string { return e.overlay }
	e.h.app.LoadConfig = func(p string) (*config.Config, error) { return config.Load(p, env) }
	return e
}

func (e *editEnv) run(args ...string) int {
	e.h.out.Reset()
	e.h.err.Reset()
	return e.h.run(append([]string{"--config", e.cfgFile}, args...)...)
}

func TestAddRmLifecycleNeverTouchesConfig(t *testing.T) {
	e := newEditEnv(t, "home")
	before, _ := os.ReadFile(e.cfgFile)
	steps := []struct {
		args []string
		want string
	}{
		{[]string{"add", "/new"}, "now protects /new"},
		{[]string{"add", "/new"}, "already protects /new"},
		{[]string{"add", "/data/sub"}, "already protects"},
		{[]string{"rm", "/new"}, "no longer protects /new"},
		{[]string{"rm", "/data/sub"}, "no longer protects /data/sub"},
		{[]string{"rm", "/data/sub"}, "already does not protect"},
		{[]string{"add", "/data/sub"}, "protects again"},
		{[]string{"add", "--exclude", "*.log"}, "now excludes *.log"},
		{[]string{"add", "--exclude", "*.log"}, "already excludes"},
		{[]string{"rm", "--exclude", "*.log"}, "no longer excludes"},
	}
	for _, s := range steps {
		if code := e.run(s.args...); code != ExitOK || !strings.Contains(e.h.out.String(), s.want) {
			t.Fatalf("%v: %d\n%s%s", s.args, code, e.h.out.String(), e.h.err.String())
		}
	}
	if after, _ := os.ReadFile(e.cfgFile); string(after) != string(before) {
		t.Fatal("the configuration file was modified")
	}
	if _, err := os.Stat(e.overlay + ".bak"); err != nil {
		t.Fatalf("previous overlay should be kept: %v", err)
	}
}

func TestAddEffectiveInConfigAndRmExclusion(t *testing.T) {
	e := newEditEnv(t, "home")
	if code := e.run("add", "/new"); code != ExitOK {
		t.Fatal(e.h.err.String())
	}
	if code := e.run("rm", "/data/sub"); code != ExitOK {
		t.Fatal(e.h.err.String())
	}
	cfg, err := e.h.app.LoadConfig(e.cfgFile)
	if err != nil {
		t.Fatal(err)
	}
	j := cfg.Jobs[0]
	if strings.Join(j.Paths, ",") != "/data,/new" || !contains(j.Exclude, "/data/sub") {
		t.Fatalf("merged: %+v", j)
	}
}

func contains(l []string, s string) bool { return indexOf(l, s) >= 0 }

func TestEditErrors(t *testing.T) {
	e := newEditEnv(t, "home", "photos")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"add", "/x"}, "choose one with --job"},
		{[]string{"add", "--job", "nope", "/x"}, "no job named"},
		{[]string{"rm", "--job", "home", "/unknown"}, "nothing to remove"},
		{[]string{"rm", "--job", "home", "--exclude", "*.tmp"}, "edit it there"},
		{[]string{"rm", "--job", "home", "--exclude", "zzz"}, "no such exclusion"},
		{[]string{"add", "--job", "home", "--exclude", ""}, "non-empty"},
		{[]string{"add", "--job", "home", "~bob/x"}, "~user"},
	} {
		if code := e.run(c.args...); code != ExitConfig || !strings.Contains(e.h.err.String(), c.want) {
			t.Errorf("%v: %d %s", c.args, code, e.h.err.String())
		}
	}
	if code := e.run("add"); code != ExitConfig || !strings.Contains(e.h.err.String(), "usage: strata add") {
		t.Errorf("usage: %d", code)
	}
	e2 := newEditEnv(t)
	if code := e2.run("add", "/x"); code != ExitConfig || !strings.Contains(e2.h.err.String(), "no job") {
		t.Errorf("no jobs: %d %s", code, e2.h.err.String())
	}
	// A broken overlay is reported, not replaced.
	e3 := newEditEnv(t, "home")
	_ = os.MkdirAll(filepath.Dir(e3.overlay), 0o700)
	_ = os.WriteFile(e3.overlay, []byte("bad ["), 0o600)
	if code := e3.run("add", "/x"); code == ExitOK {
		t.Error("broken overlay must fail")
	}
	if b, _ := os.ReadFile(e3.overlay); string(b) != "bad [" {
		t.Error("broken overlay replaced")
	}
}

func TestAddJSONAndMissingPathWarning(t *testing.T) {
	e := newEditEnv(t, "home")
	if code := e.run("--json", "add", "/definitely/not/here"); code != ExitOK {
		t.Fatal(e.h.err.String())
	}
	var doc struct {
		Command string `json:"command"`
		Job     string `json:"job"`
		Changes []struct{ Path, Action string }
	}
	if err := json.Unmarshal(e.h.out.Bytes(), &doc); err != nil || doc.Command != "add" || doc.Job != "home" || len(doc.Changes) != 1 {
		t.Fatalf("%v %s", err, e.h.out.String())
	}
	if !strings.Contains(e.h.err.String(), "does not exist") {
		t.Errorf("warning expected: %s", e.h.err.String())
	}
}
