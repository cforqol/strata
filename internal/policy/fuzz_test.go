// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"strings"
	"testing"
)

func FuzzParseRetention(f *testing.F) {
	for _, s := range []string{"", "daily=7", "daily=7 weekly=4 monthly=6", "daily=0", "daily=-1", "x=1", "daily=7 daily=8", "daily=99999999999999999999", "\x00"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		r, err := ParseRetention(s)
		if err != nil {
			return
		}
		again, err := ParseRetention(r.String())
		if err != nil || again != r {
			t.Fatalf("round trip of %q failed: %v %+v %+v", s, err, r, again)
		}
	})
}

func FuzzCleanPurgePath(f *testing.F) {
	for _, s := range []string{"", "/", ".", "a", "a/b", "/a//b/", "a/../b", "a\nb", "a\x00b", strings.Repeat("a/", 300)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		p, err := CleanPurgePath(s)
		if err != nil {
			return
		}
		if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "//") || strings.ContainsAny(p, "\x00\n") {
			t.Fatalf("CleanPurgePath(%q) = %q", s, p)
		}
		for _, part := range strings.Split(p, "/") {
			if part == ".." || part == "." || part == "" {
				t.Fatalf("CleanPurgePath(%q) = %q has a bad segment", s, p)
			}
		}
	})
}

func FuzzParseAuthorizedKey(f *testing.F) {
	f.Add(testKey)
	f.Add(`command="sh" ` + testKey)
	f.Add("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGQkT1x3m9d a\nb")
	f.Fuzz(func(t *testing.T, s string) {
		k, err := ParseAuthorizedKey(s)
		if err != nil {
			return
		}
		// Whatever is accepted must be one plain line the restricted entry can embed safely.
		if strings.ContainsAny(k, "\n\r\x00\"") || strings.HasPrefix(k, "command") {
			t.Fatalf("accepted unsafe key %q -> %q", s, k)
		}
		line := AuthorizedLine("borg", "/p", true, k)
		if strings.Count(line, "\n") != 0 || !strings.HasPrefix(line, `command="borg serve`) {
			t.Fatalf("bad line %q", line)
		}
	})
}
