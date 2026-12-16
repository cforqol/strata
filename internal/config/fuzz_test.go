// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"errors"
	"testing"
)

func FuzzParse(f *testing.F) {
	f.Add(full)
	f.Add("[destination]\nrepo_path = \"/r\"\n")
	f.Add("[[job]]\nname = \"a\"\n")
	f.Add("garbage = = =")
	f.Add("")
	f.Fuzz(func(t *testing.T, src string) {
		env := Env{Home: "/home/u", Getenv: func(string) string { return "" }}
		cfg, err := Parse([]byte(src), "cfg.toml", env)
		if err != nil {
			var ce *Error
			if !errors.As(err, &ce) || !errors.Is(err, ErrConfig) {
				t.Fatalf("a rejected configuration must be a *Error: %v", err)
			}
			return
		}
		if cfg.Destination.RepoPath == "" {
			t.Fatalf("an accepted configuration has no repository path: %q", src)
		}
		for _, j := range cfg.Jobs {
			if len(j.Paths) == 0 || j.Name == "" {
				t.Fatalf("accepted a job without name or paths: %+v", j)
			}
		}
	})
}

func FuzzParseSpan(f *testing.F) {
	for _, s := range []string{"", "30d", "0d", "-1d", "1h", "99999999999d", "d", "1.5d", "\x00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if d, err := ParseSpan(s); err == nil && d < 0 {
			t.Fatalf("negative span from %q", s)
		}
	})
}

func FuzzOverlayDecode(f *testing.F) {
	f.Add("[[job]]\nname = \"home\"\ninclude = [\"/a\"]\n")
	f.Add("[[job]]\ninclude = [\"/a\"]\n")
	f.Add("x")
	f.Fuzz(func(t *testing.T, src string) {
		var raw rawOverlay
		_ = decodeStrict([]byte(src), "overlay.toml", &raw)
	})
}
