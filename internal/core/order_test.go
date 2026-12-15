// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"testing"
	"time"
)

func TestNewerThanOrdersTiesByName(t *testing.T) {
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	a, b := Snapshot{Name: "a", Time: t0}, Snapshot{Name: "b", Time: t0}
	older := Snapshot{Name: "z", Time: t0.Add(-time.Second)}
	if !b.NewerThan(a) || a.NewerThan(b) || a.NewerThan(a) {
		t.Fatal("ties must break by name, strictly")
	}
	if !a.NewerThan(older) || older.NewerThan(a) {
		t.Fatal("time must dominate the name")
	}
}
