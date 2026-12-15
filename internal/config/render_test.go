// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderRoundTripsAndEscapes(t *testing.T) {
	env := testEnv(t)
	for _, in := range []InitInput{
		{RepoPath: "/srv/borg"},
		{Host: "nas.lan", User: "borg", Port: 2222, RepoPath: "laptop", PassphraseFile: "/p w", Protect: []string{"/home/u", "/etc"}},
		{RepoPath: "/odd \"quoted\" \\ back"},
	} {
		src := Render(in)
		c, err := Parse([]byte(src), "c.toml", env)
		if err != nil {
			t.Fatalf("%v\n%s", err, src)
		}
		wantJobs := 0
		if len(in.Protect) > 0 {
			wantJobs = 1
		}
		if c.Destination.RepoPath != in.RepoPath || c.Destination.Host != in.Host || len(c.Jobs) != wantJobs {
			t.Errorf("round trip lost data: %+v", c)
		}
	}
	// Control characters are escaped faithfully, then rejected by validation, not corrupted by the writer.
	if _, err := Parse([]byte(Render(InitInput{RepoPath: "/a\nb"})), "c.toml", env); err == nil {
		t.Error("control characters accepted")
	}
	if !strings.Contains(Render(InitInput{RepoPath: "/r"}), "never rewrites") {
		t.Error("header missing")
	}
	if got := quote("a\"b\\c\n\x01"); got != `"a\"b\\c\u000A\u0001"` {
		t.Errorf("quote: %s", got)
	}
}

func TestWriteNewOnce(t *testing.T) {
	p := filepath.Join(t.TempDir(), "deep", "strata", "config.toml")
	if err := WriteNew(p, "a = 1\n"); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("%v %v", st, err)
	}
	if ds, _ := os.Stat(filepath.Dir(p)); ds.Mode().Perm() != 0o700 {
		t.Errorf("dir mode %v", ds.Mode())
	}
	if err := WriteNew(p, "b = 2\n"); !errors.Is(err, ErrExists) {
		t.Fatalf("second write: %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != "a = 1\n" {
		t.Fatalf("existing file changed: %q", b)
	}
	if err := WriteNew(filepath.Join(p, "x", "y"), "z"); err == nil {
		t.Error("path through a file accepted")
	}
	if err := WriteNew(t.TempDir(), "z"); err == nil {
		t.Error("a directory is not a writable config file")
	}
}
