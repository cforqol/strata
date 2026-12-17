// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Result values of a job attempt.
const (
	ResultOK      = "ok"
	ResultWarning = "warning" // snapshot made, but not everything could be read
	ResultFailed  = "failed"
	ResultSkipped = "skipped"
)

// JobState is what is remembered about one job (plan 8.6).
type JobState struct {
	Job          string    `json:"job"`
	LastAttempt  time.Time `json:"last_attempt"`
	LastSuccess  time.Time `json:"last_success"`
	DurationSecs float64   `json:"duration_seconds"`
	Bytes        int64     `json:"bytes"` // newly stored bytes of the last successful snapshot
	SnapshotName string    `json:"snapshot_name,omitempty"`
	SnapshotID   string    `json:"snapshot_id,omitempty"`
	Result       string    `json:"result"`
	ExitCode     int       `json:"exit_code"`
	// Error is a bounded excerpt of the engine's complaint, never a full trace.
	Error string `json:"error,omitempty"`
}

// State is the whole local record.
type State struct {
	Version int                 `json:"version"`
	Jobs    map[string]JobState `json:"jobs"`
	// Notified remembers when each throttled event was last delivered (plan 17).
	Notified map[string]time.Time `json:"notified,omitempty"`
	// Verify remembers the verification tiers (plan 16).
	Verify map[string]VerifyState `json:"verify,omitempty"`
}

// ErrCorruptState means the file could not be read; the returned State is
// empty and usable (the record is advisory, never authoritative).
var ErrCorruptState = errors.New("state file unreadable")

// errBadJSON marks content that is present but malformed: the only case Update heals.
var errBadJSON = errors.New("malformed content")

// MaxErrorExcerpt bounds the stored engine error.
const MaxErrorExcerpt = 300

// Excerpt makes an engine message safe to store and show: control characters
// and newlines become spaces, runs of whitespace collapse, length is bounded
// on a rune boundary.
func Excerpt(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == utf8.RuneError {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > MaxErrorExcerpt {
		cut := MaxErrorExcerpt
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + "..."
	}
	return s
}

// StateStore keeps the record in one small JSON file.
type StateStore struct{ Path string }

// Load reads the record; a missing file is an empty record.
func (s StateStore) Load() (State, error) {
	empty := State{Version: 1, Jobs: map[string]JobState{}}
	b, err := os.ReadFile(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return empty, fmt.Errorf("%w: %w", ErrCorruptState, err)
	}
	var st State
	if err := json.Unmarshal(b, &st); err != nil || st.Jobs == nil {
		return empty, fmt.Errorf("%w: %w: %s", ErrCorruptState, errBadJSON, s.Path)
	}
	return st, nil
}

// Save writes the record atomically (temporary file in the same directory,
// then rename), readable by the owner only.
func (s StateStore) Save(st State) error {
	st.Version = 1
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".state-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, s.Path); err != nil {
		_ = os.Remove(name)
		return err
	}
	if d, err := os.Open(dir); err == nil { // #nosec G304 -- the state directory
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// Update applies fn to the freshest record under an exclusive lock and saves
// it, so concurrent writers (a run, a verification, a notification) change
// only their own keys and never overwrite each other with a stale copy.
func (s StateStore) Update(fn func(*State)) error {
	unlock, err := lockWait(s.Path+".lock", 10*time.Second)
	if err != nil {
		return err
	}
	defer unlock()
	st, lerr := s.Load()
	if lerr != nil && !errors.Is(lerr, errBadJSON) {
		return lerr // unreadable (permissions, I/O): never overwrite what could not be read
	}
	// malformed content heals by being rewritten
	if st.Jobs == nil {
		st.Jobs = map[string]JobState{}
	}
	fn(&st)
	return s.Save(st)
}

// lockWait takes the exclusive lock at path, polling until the deadline.
func lockWait(path string, d time.Duration) (func(), error) {
	deadline := time.Now().Add(d)
	for {
		unlock, ok, err := FileLock(path)
		if err != nil {
			return nil, err
		}
		if ok {
			return unlock, nil
		}
		if time.Now().After(deadline) {
			return nil, errors.New("the run record is busy")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Sorted returns the job records by name.
func (st State) Sorted() []JobState {
	out := make([]JobState, 0, len(st.Jobs))
	for _, j := range st.Jobs {
		out = append(out, j)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Job < out[j].Job })
	return out
}
