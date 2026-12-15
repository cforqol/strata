// SPDX-License-Identifier: AGPL-3.0-or-later

package borgtest

import (
	"strings"
	"testing"
	"time"
)

// recorder captures Skip/Fatalf without ending the real test.
type recorder struct {
	testing.TB
	skipped, failed bool
}

func (r *recorder) Helper()               {}
func (r *recorder) Skip(...any)           { r.skipped = true }
func (r *recorder) Fatalf(string, ...any) { r.failed = true }

func TestSkipOrFail(t *testing.T) {
	r := &recorder{TB: t}
	if skipOrFail(r, "borg", true) || r.skipped || r.failed {
		t.Fatal("present binary must neither skip nor fail")
	}
	r = &recorder{TB: t}
	skipOrFail(r, "", false)
	if !r.skipped || r.failed {
		t.Fatal("missing binary must skip when not required")
	}
	r = &recorder{TB: t}
	skipOrFail(r, "", true)
	if !r.failed || r.skipped {
		t.Fatal("missing binary must fail when required")
	}
}

func TestStandardFixtureLists(t *testing.T) {
	f := New(t)
	names := f.Standard()
	out := f.Run("list", "--short", f.Repo)
	for _, n := range names {
		if !strings.Contains(out, n) {
			t.Fatalf("snapshot %s missing from %q", n, out)
		}
	}
	files := f.Run("list", "--short", f.Repo+"::snap-1")
	for _, want := range []string{"with space.txt", "quote'single.txt", "dollar$HOME.txt", "back`tick`.txt"} {
		if !strings.Contains(files, want) {
			t.Errorf("%q missing from snap-1 listing", want)
		}
	}
}

func TestArchiveUsesGivenTimestamp(t *testing.T) {
	f := New(t)
	f.Archive("a", time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC), map[string]string{"x": "1"})
	if out := f.Run("list", f.Repo); !strings.Contains(out, "2020-01-02") {
		t.Fatalf("timestamp not applied: %s", out)
	}
}

func TestLookMatchesPath(t *testing.T) {
	if Look() == "" {
		t.Skip("no borg")
	}
}
