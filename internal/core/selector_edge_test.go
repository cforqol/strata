// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"strings"
	"testing"
	"time"
)

func TestRelativeMonthsClampToMonthEnd(t *testing.T) {
	now := time.Date(2025, 3, 31, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		sel  string
		want time.Time
	}{
		{"@~1mo", time.Date(2025, 2, 28, 12, 0, 0, 0, time.UTC)},
		{"@~1y", time.Date(2024, 3, 31, 12, 0, 0, 0, time.UTC)},
		{"@~13mo", time.Date(2024, 2, 29, 12, 0, 0, 0, time.UTC)},
	} {
		s, err := ParseSelector(tc.sel, time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.cutoff(Env{Now: now}); !got.Equal(tc.want) {
			t.Errorf("%s: %v want %v", tc.sel, got, tc.want)
		}
	}
}

func TestRelativeRejectsHugeNumbers(t *testing.T) {
	for _, s := range []string{"@~99999999999999999999d", "@~1000000d", "@~9999999999h"} {
		if _, err := ParseSelector(s, time.UTC); err == nil {
			t.Errorf("%s accepted", s)
		}
	}
	if _, err := ParseSelector("@~999999d", time.UTC); err != nil {
		t.Errorf("the bound itself is allowed: %v", err)
	}
}

// A date keeps its calendar day even when resolved with another zone.
func TestDateSelectorKeepsItsDay(t *testing.T) {
	ny, _ := time.LoadLocation("America/New_York")
	s, err := ParseSelector("@2024-11-20", ny)
	if err != nil {
		t.Fatal(err)
	}
	got := s.cutoff(Env{Loc: ny})
	if want := time.Date(2024, 11, 20, 23, 59, 59, 999999999, ny); !got.Equal(want) {
		t.Errorf("%v want %v", got, want)
	}
	if other := s.cutoff(Env{Loc: time.UTC}); other.Day() != 20 {
		t.Errorf("a different resolve zone shifted the day: %v", other)
	}
}

// A name of the maximum length keeps round-tripping through String() (found by the fuzz job).
func TestMaxLengthNameRoundTrips(t *testing.T) {
	name := strings.Repeat("a", maxSelectorLen)
	s, err := ParseSelector("@"+name, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := ParseSelector(s.String(), time.UTC); err != nil || again != s {
		t.Fatalf("%v %v", again, err)
	}
	if _, err := ParseSelector("@"+name+"a", time.UTC); err == nil {
		t.Fatal("one byte over the limit must be refused")
	}
}
