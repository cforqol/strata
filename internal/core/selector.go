// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// SelectorKind says how a selector names a snapshot (plan 6).
type SelectorKind int

// Selector kinds.
const (
	SelLatest   SelectorKind = iota // omitted or @latest
	SelDate                         // @2024-11-20: newest at or before the end of that local day
	SelInstant                      // @2024-11-20T15:04[:05] (local) or RFC 3339: newest at or before that instant
	SelRelative                     // @~3d: newest at or before now minus the span
	SelName                         // @<exact name>
)

// Selector names one snapshot in a uniform way for every command.
type Selector struct {
	Kind SelectorKind
	Name string    // SelName
	At   time.Time // SelInstant (absolute), SelDate (midnight, local)
	// Relative span (SelRelative): N units of Unit, where Unit is one of
	// m, h, d, w, mo, y. Months and years use calendar arithmetic.
	N    int
	Unit string
}

// Selector errors.
var (
	// ErrBadSelector means the text is not a valid selector.
	ErrBadSelector = errors.New("invalid snapshot selector")
	// ErrNoSnapshot means no snapshot satisfies the selector.
	ErrNoSnapshot = errors.New("no matching snapshot")
)

// SelectorError describes a selector failure and, when helpful, the earliest
// snapshot that exists so the message can teach (plan 7.5).
type SelectorError struct {
	Input    string
	Err      error
	Detail   string
	Earliest *Snapshot
}

func (e *SelectorError) Error() string {
	s := fmt.Sprintf("%s %q", e.Err, e.Input)
	if e.Detail != "" {
		s += ": " + e.Detail
	}
	return s
}

func (e *SelectorError) Unwrap() error { return e.Err }

var (
	dateRe     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	instantRe  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2})?$`)
	relativeRe = regexp.MustCompile(`^~(\d{1,6})(m|h|d|w|mo|y)$`)
)

// maxNameLen bounds a selector so hostile input cannot cost memory.
const maxSelectorLen = 4096

// ParseSelector parses selector text. The empty string and "@latest" mean the
// newest snapshot. Text without a leading "@" is an exact snapshot name (so
// plain names keep working). "@=NAME" forces an exact name even when NAME looks
// like a date, "latest" or a relative span. Dates and clock times are
// interpreted in loc (the user's local zone); a nil loc means UTC.
func ParseSelector(s string, loc *time.Location) (Selector, error) {
	bad := func(detail string) (Selector, error) {
		return Selector{}, &SelectorError{Input: s, Err: ErrBadSelector, Detail: detail}
	}
	// The limit applies to the text after "@" and "@=", so the canonical form
	// that String() prints for a name of the maximum length parses again.
	n := len(s)
	if strings.HasPrefix(s, "@=") {
		n -= 2
	} else if strings.HasPrefix(s, "@") {
		n--
	}
	if n > maxSelectorLen || strings.ContainsRune(s, 0) {
		return bad("too long or contains NUL")
	}
	if loc == nil {
		loc = time.UTC
	}
	if s == "" {
		return Selector{Kind: SelLatest}, nil
	}
	if !strings.HasPrefix(s, "@") {
		return Selector{Kind: SelName, Name: s}, nil
	}
	body := s[1:]
	switch {
	case body == "":
		return bad("nothing after @")
	case body == "latest":
		return Selector{Kind: SelLatest}, nil
	case strings.HasPrefix(body, "="):
		if len(body) == 1 {
			return bad("no name after @=")
		}
		return Selector{Kind: SelName, Name: body[1:]}, nil
	case dateRe.MatchString(body):
		t, err := time.ParseInLocation("2006-01-02", body, loc)
		if err != nil {
			return bad("not a real calendar date")
		}
		return Selector{Kind: SelDate, At: t}, nil
	case instantRe.MatchString(body):
		layout := "2006-01-02T15:04"
		if len(body) == 19 {
			layout = "2006-01-02T15:04:05"
		}
		t, err := time.ParseInLocation(layout, body, loc)
		if err != nil {
			return bad("not a real date and time")
		}
		return Selector{Kind: SelInstant, At: t}, nil
	case relativeRe.MatchString(body):
		m := relativeRe.FindStringSubmatch(body)
		n, err := strconv.Atoi(m[1])
		if err != nil || n > maxRelative {
			return bad("that is too far back; use a smaller number")
		}
		return Selector{Kind: SelRelative, N: n, Unit: m[2]}, nil
	case strings.HasPrefix(body, "~"):
		return bad("relative form is @~<number><m|h|d|w|mo|y>, for example @~3d")
	}
	if t, err := time.Parse(time.RFC3339, body); err == nil {
		return Selector{Kind: SelInstant, At: t}, nil
	}
	return Selector{Kind: SelName, Name: body}, nil
}

// Env is the context a selector is resolved in. Now and Loc are injected so
// resolution is deterministic in tests.
type Env struct {
	Now time.Time
	Loc *time.Location // zone for SelDate; nil means UTC
	// Scope, when set, restricts @latest and the time-based selectors to
	// matching snapshots ("latest is job-scoped when a job is named").
	Scope func(Snapshot) bool
}

// maxRelative bounds @~N so the arithmetic below cannot overflow.
const maxRelative = 1_000_000

// addMonths moves t by n months and clamps the day to the end of the target
// month (31 March minus one month is 28 or 29 February, not 3 March).
func addMonths(t time.Time, n int) time.Time {
	y, m, d := t.Date()
	first := time.Date(y, m+time.Month(n), 1, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
	last := time.Date(first.Year(), first.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()
	if d > last {
		d = last
	}
	return time.Date(first.Year(), first.Month(), d, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
}

// cutoff returns the inclusive upper time bound of a time-based selector.
func (s Selector) cutoff(env Env) time.Time {
	switch s.Kind {
	case SelDate:
		loc := env.Loc
		if loc == nil {
			loc = time.UTC
		}
		d := s.At // already in the zone it was parsed in: its calendar day is the one meant
		return time.Date(d.Year(), d.Month(), d.Day()+1, 0, 0, 0, 0, loc).Add(-time.Nanosecond)
	case SelInstant:
		return s.At
	case SelRelative:
		now := env.Now
		switch s.Unit {
		case "m":
			return now.Add(-time.Duration(s.N) * time.Minute)
		case "h":
			return now.Add(-time.Duration(s.N) * time.Hour)
		case "d":
			return now.AddDate(0, 0, -s.N)
		case "w":
			return now.AddDate(0, 0, -7*s.N)
		case "mo":
			return addMonths(now, -s.N)
		default: // "y"
			return addMonths(now, -12*s.N)
		}
	}
	return time.Time{}
}

// Pick chooses the snapshot the selector names from snaps (any order).
func (s Selector) Pick(snaps []Snapshot, env Env) (Snapshot, error) {
	sorted := append([]Snapshot(nil), snaps...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].NewerThan(sorted[j]) })
	input := s.String()
	if s.Kind == SelName {
		for _, sn := range sorted {
			if sn.Name == s.Name {
				return sn, nil
			}
		}
		return Snapshot{}, &SelectorError{Input: input, Err: ErrNoSnapshot, Detail: "no snapshot has that name"}
	}
	var scoped []Snapshot
	for _, sn := range sorted {
		if env.Scope == nil || env.Scope(sn) {
			scoped = append(scoped, sn)
		}
	}
	if len(scoped) == 0 {
		return Snapshot{}, &SelectorError{Input: input, Err: ErrNoSnapshot, Detail: "there are no snapshots yet"}
	}
	if s.Kind == SelLatest {
		return scoped[0], nil
	}
	limit := s.cutoff(env)
	for _, sn := range scoped {
		if !sn.Time.After(limit) {
			return sn, nil
		}
	}
	earliest := scoped[len(scoped)-1]
	return Snapshot{}, &SelectorError{Input: input, Err: ErrNoSnapshot,
		Detail:   "no snapshot at or before " + limit.UTC().Format(time.RFC3339) + "; the earliest is " + earliest.Name + " at " + earliest.Time.UTC().Format(time.RFC3339),
		Earliest: &earliest}
}

// String renders the selector in its canonical "@..." form.
func (s Selector) String() string {
	switch s.Kind {
	case SelLatest:
		return "@latest"
	case SelDate:
		return "@" + s.At.Format("2006-01-02")
	case SelInstant:
		return "@" + s.At.Format("2006-01-02T15:04:05")
	case SelRelative:
		return fmt.Sprintf("@~%d%s", s.N, s.Unit)
	}
	return "@=" + s.Name
}

// SelectSnapshot parses text and picks the snapshot it names from fs.
func SelectSnapshot(ctx context.Context, fs FS, text string, env Env) (Snapshot, error) {
	sel, err := ParseSelector(text, env.Loc)
	if err != nil {
		return Snapshot{}, err
	}
	snaps, err := fs.Snapshots(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	return sel.Pick(snaps, env)
}
