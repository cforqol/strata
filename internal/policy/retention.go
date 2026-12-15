// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/cforqol/strata/internal/adapter"
)

// Retention is a snapshot-keeping policy (plan 8.4): how many of the newest
// snapshot per hour, day, week, month and year to keep.
//
// Rule of thumb: the number of snapshots is nearly free, because identical
// data is stored once; what costs space is the volume of data that changes
// between snapshots (churn). Keeping 90 dailies of a mostly static home
// directory costs little; keeping 7 of a directory of VM images that is
// rewritten daily costs a lot.
type Retention struct {
	Hourly, Daily, Weekly, Monthly, Yearly int
}

const maxKeep = 100000

// ParseRetention reads "daily=7 weekly=4 monthly=6". Units may appear once
// each, in any order; counts are positive integers.
func ParseRetention(s string) (Retention, error) {
	var r Retention
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return r, fmt.Errorf("retention is empty; write it like %q", DefaultRetention)
	}
	seen := map[string]bool{}
	for _, f := range fields {
		unit, num, ok := strings.Cut(f, "=")
		n, err := strconv.Atoi(num)
		if !ok || err != nil || n < 1 || n > maxKeep {
			return Retention{}, fmt.Errorf("retention item %q must look like daily=7 (a count from 1 to %d)", f, maxKeep)
		}
		if seen[unit] {
			return Retention{}, fmt.Errorf("retention unit %q given twice", unit)
		}
		seen[unit] = true
		switch unit {
		case "hourly":
			r.Hourly = n
		case "daily":
			r.Daily = n
		case "weekly":
			r.Weekly = n
		case "monthly":
			r.Monthly = n
		case "yearly":
			r.Yearly = n
		default:
			return Retention{}, fmt.Errorf("unknown retention unit %q (hourly, daily, weekly, monthly, yearly)", unit)
		}
	}
	return r, nil
}

// String renders the canonical form: longest unit last, e.g. "daily=7 weekly=4".
func (r Retention) String() string {
	var parts []string
	for _, u := range []struct {
		name string
		n    int
	}{{"hourly", r.Hourly}, {"daily", r.Daily}, {"weekly", r.Weekly}, {"monthly", r.Monthly}, {"yearly", r.Yearly}} {
		if u.n > 0 {
			parts = append(parts, u.name+"="+strconv.Itoa(u.n))
		}
	}
	return strings.Join(parts, " ")
}

// PruneOptions maps the policy onto the engine's prune, scoped to prefix.
func (r Retention) PruneOptions(prefix string) adapter.PruneOptions {
	return adapter.PruneOptions{Prefix: prefix, TimestampSuffix: true, Hourly: r.Hourly, Daily: r.Daily, Weekly: r.Weekly, Monthly: r.Monthly, Yearly: r.Yearly}
}
