// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"context"
	"errors"
	"math/rand"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // zone database for DST tests on machines without one

	"github.com/cforqol/strata/internal/adapter"
)

func mustLoc(t testing.TB, name string) *time.Location {
	t.Helper()
	l, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestParseSelector(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	for in, want := range map[string]Selector{
		"":                    {Kind: SelLatest},
		"@latest":             {Kind: SelLatest},
		"@~3d":                {Kind: SelRelative, N: 3, Unit: "d"},
		"@~90m":               {Kind: SelRelative, N: 90, Unit: "m"},
		"@~2mo":               {Kind: SelRelative, N: 2, Unit: "mo"},
		"@~1y":                {Kind: SelRelative, N: 1, Unit: "y"},
		"@~4w":                {Kind: SelRelative, N: 4, Unit: "w"},
		"@~12h":               {Kind: SelRelative, N: 12, Unit: "h"},
		"plain-name":          {Kind: SelName, Name: "plain-name"},
		"@host-2024-11-20_01": {Kind: SelName, Name: "host-2024-11-20_01"},
		"@=latest":            {Kind: SelName, Name: "latest"},
		"@=2024-11-20":        {Kind: SelName, Name: "2024-11-20"},
		"@weird name `x`$":    {Kind: SelName, Name: "weird name `x`$"},
	} {
		got, err := ParseSelector(in, ny)
		if err != nil || got != want {
			t.Errorf("%q: %+v %v, want %+v", in, got, err, want)
		}
	}
	d, err := ParseSelector("@2024-11-20", ny)
	if err != nil || d.Kind != SelDate || d.At.Location() != ny || d.At.Hour() != 0 {
		t.Errorf("date: %+v %v", d, err)
	}
	i, err := ParseSelector("@2024-11-20T15:04:05", ny)
	if err != nil || i.Kind != SelInstant || !i.At.Equal(time.Date(2024, 11, 20, 15, 4, 5, 0, ny)) {
		t.Errorf("instant: %+v %v", i, err)
	}
	i, _ = ParseSelector("@2024-11-20T15:04", nil)
	if !i.At.Equal(time.Date(2024, 11, 20, 15, 4, 0, 0, time.UTC)) {
		t.Errorf("nil loc must mean UTC: %v", i.At)
	}
	r, err := ParseSelector("@2024-11-20T15:04:05+02:00", ny)
	if err != nil || !r.At.Equal(time.Date(2024, 11, 20, 13, 4, 5, 0, time.UTC)) {
		t.Errorf("rfc3339: %+v %v", r, err)
	}
	for _, in := range []string{"@", "@=", "@~", "@~d", "@~3x", "@~3", "@~-3d", "@2024-13-40", "@2024-02-30", "@2024-11-20T25:00", "@~9999999d", "a\x00b", "@" + strings.Repeat("x", 5000)} {
		_, err := ParseSelector(in, ny)
		if !errors.Is(err, ErrBadSelector) {
			t.Errorf("%q accepted: %v", in, err)
		}
	}
}

func snap(name string, t time.Time) Snapshot { return Snapshot{Name: name, Time: t} }

func TestPickSemantics(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	// 22:30 on the 20th in New York is 03:30 UTC on the 21st.
	late20 := time.Date(2024, 11, 20, 22, 30, 0, 0, ny)
	snaps := []Snapshot{
		snap("c", time.Date(2024, 11, 22, 8, 0, 0, 0, time.UTC)),
		snap("a", time.Date(2024, 11, 18, 8, 0, 0, 0, time.UTC)),
		snap("late20", late20.UTC()),
		snap("b", time.Date(2024, 11, 19, 8, 0, 0, 0, time.UTC)),
	}
	env := Env{Now: time.Date(2024, 11, 22, 12, 0, 0, 0, time.UTC), Loc: ny}
	pick := func(sel string, env Env) (string, error) {
		s, err := ParseSelector(sel, env.Loc)
		if err != nil {
			t.Fatal(err)
		}
		got, err := s.Pick(snaps, env)
		return got.Name, err
	}
	for sel, want := range map[string]string{
		"": "c", "@latest": "c", "@b": "b", "@=a": "a",
		"@2024-11-20": "late20", // local end of day includes 22:30 NY even though that is the 21st UTC
		"@2024-11-19": "b", "@2024-11-22": "c", "@2030-01-01": "c",
		"@2024-11-20T22:29": "b", "@2024-11-20T22:30": "late20", "@2024-11-20T22:30:01": "late20",
		"@~1d": "late20", "@~2d": "b", "@~3d": "b", "@~4d": "a", "@~1w": "", "@~1h": "c", "@~1y": "",
	} {
		got, err := pick(sel, env)
		if want == "" {
			if !errors.Is(err, ErrNoSnapshot) {
				t.Errorf("%s: %q %v, want no snapshot", sel, got, err)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", sel, got, err, want)
		}
	}
	// The same date resolves differently in UTC: 2024-11-20 UTC ends before late20.
	if got, _ := pick("@2024-11-20", Env{Now: env.Now, Loc: time.UTC}); got != "b" {
		t.Errorf("UTC date: %q", got)
	}
	// Before everything: teaching error names the earliest snapshot.
	_, err := pick("@2000-01-01", env)
	var se *SelectorError
	if !errors.As(err, &se) || se.Earliest == nil || se.Earliest.Name != "a" || !strings.Contains(err.Error(), "the earliest is a") {
		t.Errorf("teaching error: %v", err)
	}
	if _, err := pick("@nope", env); !errors.Is(err, ErrNoSnapshot) {
		t.Errorf("unknown name: %v", err)
	}
	if _, err := (Selector{Kind: SelLatest}).Pick(nil, env); !errors.Is(err, ErrNoSnapshot) {
		t.Errorf("empty repo: %v", err)
	}
}

func TestScopedLatest(t *testing.T) {
	snaps := []Snapshot{snap("docs-2", time.Unix(200, 0)), snap("photos-9", time.Unix(900, 0)), snap("docs-1", time.Unix(100, 0))}
	docs := Env{Scope: func(s Snapshot) bool { return strings.HasPrefix(s.Name, "docs-") }}
	got, err := (Selector{Kind: SelLatest}).Pick(snaps, docs)
	if err != nil || got.Name != "docs-2" {
		t.Fatalf("job-scoped latest: %v %v", got, err)
	}
	got, _ = (Selector{Kind: SelLatest}).Pick(snaps, Env{})
	if got.Name != "photos-9" {
		t.Fatalf("repository-wide latest: %v", got)
	}
	none := Env{Scope: func(Snapshot) bool { return false }}
	if _, err := (Selector{Kind: SelLatest}).Pick(snaps, none); !errors.Is(err, ErrNoSnapshot) {
		t.Fatalf("empty scope: %v", err)
	}
}

func TestCalendarUnits(t *testing.T) {
	now := time.Date(2024, 3, 31, 12, 0, 0, 0, time.UTC)
	for sel, want := range map[Selector]time.Time{
		{Kind: SelRelative, N: 30, Unit: "m"}: now.Add(-30 * time.Minute),
		{Kind: SelRelative, N: 1, Unit: "w"}:  now.AddDate(0, 0, -7),
		{Kind: SelRelative, N: 1, Unit: "mo"}: time.Date(2024, 2, 29, 12, 0, 0, 0, time.UTC), // clamped, not 2 March
		{Kind: SelRelative, N: 1, Unit: "y"}:  now.AddDate(-1, 0, 0),
	} {
		if got := sel.cutoff(Env{Now: now}); !got.Equal(want) {
			t.Errorf("%+v: %v want %v", sel, got, want)
		}
	}
}

// Property: for random repositories and targets, Pick equals a brute-force
// "newest snapshot not after the cutoff", and the result is never after it.
func TestPickMatchesBruteForce(t *testing.T) {
	rng := rand.New(rand.NewSource(42)) // #nosec G404 -- deterministic test randomness
	base := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	for iter := 0; iter < 500; iter++ {
		n := 1 + rng.Intn(12)
		snaps := make([]Snapshot, n)
		for i := range snaps {
			snaps[i] = snap(string(rune('a'+i)), base.Add(time.Duration(rng.Intn(60*24))*time.Hour))
		}
		target := base.Add(time.Duration(rng.Intn(70*24)) * time.Hour)
		sel := Selector{Kind: SelInstant, At: target}
		got, err := sel.Pick(snaps, Env{})
		var best *Snapshot
		for i := range snaps {
			s := snaps[i]
			if !s.Time.After(target) && (best == nil || s.Time.After(best.Time) || (s.Time.Equal(best.Time) && s.Name > best.Name)) {
				best = &s
			}
		}
		switch {
		case best == nil && !errors.Is(err, ErrNoSnapshot):
			t.Fatalf("iter %d: expected no match, got %v %v", iter, got, err)
		case best != nil && (err != nil || got.Name != best.Name || got.Time.After(target)):
			t.Fatalf("iter %d: got %v %v want %v", iter, got, err, *best)
		}
	}
}

func TestSelectorStringRoundTrip(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	for _, in := range []string{"@latest", "@2024-11-20", "@2024-11-20T15:04:05", "@~3d", "@=name with space"} {
		s, err := ParseSelector(in, ny)
		if err != nil {
			t.Fatal(err)
		}
		again, err := ParseSelector(s.String(), ny)
		if err != nil || again != s {
			t.Errorf("%q -> %q -> %+v %v", in, s.String(), again, err)
		}
	}
}

func FuzzParseSelector(f *testing.F) {
	for _, s := range []string{"", "@latest", "@~3d", "@2024-11-20", "@=x", "@~", "@\x00", "@2024-02-30T99:99"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		sel, err := ParseSelector(s, time.UTC)
		if err != nil {
			if !errors.Is(err, ErrBadSelector) {
				t.Fatalf("unexpected error type: %v", err)
			}
			return
		}
		// Anything accepted must resolve without panicking and re-parse stably.
		_, _ = sel.Pick([]Snapshot{snap("x", time.Unix(1, 0))}, Env{Now: time.Unix(1e9, 0)})
		if again, err := ParseSelector(sel.String(), time.UTC); err != nil || again.Kind != sel.Kind {
			t.Fatalf("%q -> %q not stable: %v", s, sel.String(), err)
		}
	})
}

func TestSelectSnapshot(t *testing.T) {
	src := &fakeSource{listing: adapter.Listing{Archives: []adapter.ArchiveInfo{
		{Name: "old", ID: "1", Time: time.Unix(100, 0).UTC()}, {Name: "new", ID: "2", Time: time.Unix(200, 0).UTC()}}}}
	d := NewDirect(src, nil)
	ctx := context.Background()
	if s, err := SelectSnapshot(ctx, d, "@latest", Env{}); err != nil || s.Name != "new" {
		t.Fatalf("%v %v", s, err)
	}
	if _, err := SelectSnapshot(ctx, d, "@~", Env{}); !errors.Is(err, ErrBadSelector) {
		t.Fatalf("%v", err)
	}
	src.err = errors.New("boom")
	if _, err := SelectSnapshot(ctx, d, "", Env{}); err == nil {
		t.Fatal("source error swallowed")
	}
}

func TestNewerThanTotalOrder(t *testing.T) {
	a := snap("a", time.Unix(100, 0))
	b := snap("b", time.Unix(100, 0))
	c := snap("c", time.Unix(200, 0))
	if !c.NewerThan(a) || a.NewerThan(c) || !b.NewerThan(a) || a.NewerThan(b) || a.NewerThan(a) {
		t.Fatal("ordering is not a strict total order")
	}
}
