// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/cforqol/strata/internal/adapter"
)

// DefaultExclusionMarker is the standard marker file: a directory holding it
// is left out of every job (plan 8.1).
const DefaultExclusionMarker = ".nobackup"

// Job is a named set of paths to protect (plan 8.1). Defaults are applied
// by the configuration loader (excludes, retention, compression) and here
// (single filesystem, exclusion marker); a Job built in code is completed with
// WithDefaults.
type Job struct {
	Name        string
	Paths       []string
	Exclude     []string
	Retention   string
	Compression string
	PreHook     []string // argv, never a shell string; failure skips the job
	PostHook    []string // argv; runs after the job whatever happened; failure only warns
	// CrossFileSystems turns the single-filesystem default off for this job.
	CrossFileSystems bool
}

var jobNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// Default values applied when a job leaves them empty.
const (
	DefaultRetention   = "daily=7 weekly=4 monthly=6"
	DefaultCompression = "zstd,3"
)

// DefaultExcludes are the cache directories every job leaves out (plan 8.1).
var DefaultExcludes = []string{"*/.cache", "*/Cache", "*/node_modules/.cache", "*/.Trash*", "*/lost+found"}

// WithDefaults returns j with every unset default filled in and the standard
// excludes present exactly once.
func (j Job) WithDefaults() Job {
	if j.Retention == "" {
		j.Retention = DefaultRetention
	}
	if j.Compression == "" {
		j.Compression = DefaultCompression
	}
	have := map[string]bool{}
	var ex []string
	for _, e := range append(append([]string(nil), DefaultExcludes...), j.Exclude...) {
		if !have[e] {
			have[e] = true
			ex = append(ex, e)
		}
	}
	j.Exclude = ex
	return j
}

// Validate reports a job that cannot be run.
func (j Job) Validate() error {
	switch {
	case !jobNameRe.MatchString(j.Name):
		return fmt.Errorf("job name %q: use lowercase letters, digits, - and _ (max 64)", j.Name)
	case len(j.Paths) == 0:
		return fmt.Errorf("job %q has no paths", j.Name)
	}
	if _, err := ParseRetention(j.WithDefaults().Retention); err != nil {
		return fmt.Errorf("job %q: %w", j.Name, err)
	}
	for _, h := range [][]string{j.PreHook, j.PostHook} {
		if h != nil && (len(h) == 0 || h[0] == "") {
			return fmt.Errorf("job %q: hooks are argument lists, never shell strings", j.Name)
		}
	}
	return nil
}

// CreateOptions maps the job to borg's snapshot options.
func (j Job) CreateOptions() adapter.CreateOptions {
	d := j.WithDefaults()
	return adapter.CreateOptions{OneFileSystem: !j.CrossFileSystems, Compression: d.Compression,
		Excludes: d.Exclude, ExcludeIfPresent: []string{DefaultExclusionMarker}}
}

// Prefix is what all of the job's snapshot names start with; retention is
// scoped to it so one job never prunes another's snapshots.
func (j Job) Prefix() string { return j.Name + "-" }

// SnapshotName is the name of the job's snapshot made at t.
func (j Job) SnapshotName(t time.Time) string {
	return j.Prefix() + t.UTC().Format("20060102T150405Z")
}

// ErrNoJobs means there is nothing to run.
var ErrNoJobs = errors.New("no jobs configured")

// SelectJobs returns the named jobs (all when names is empty), in
// configuration order, or an error naming an unknown job.
func SelectJobs(all []Job, names []string) ([]Job, error) {
	if len(all) == 0 {
		return nil, ErrNoJobs
	}
	if len(names) == 0 {
		return all, nil
	}
	var out []Job
	for _, n := range names {
		found := false
		for _, j := range all {
			if j.Name == n {
				out, found = append(out, j), true
				break
			}
		}
		if !found {
			var have []string
			for _, j := range all {
				have = append(have, j.Name)
			}
			return nil, fmt.Errorf("unknown job %q (configured: %s)", n, strings.Join(have, ", "))
		}
	}
	return out, nil
}
