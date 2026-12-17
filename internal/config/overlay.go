// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"strings"
)

// The overlay is owned by the tool (plan 10.1). It is merged at load time and
// is purely additive: includes and exclusions are appended, never reordered or
// removed. If order matters, the user edits the main file.
type rawOverlay struct {
	Job []struct {
		Name    *string  `toml:"name"`
		Include []string `toml:"include"`
		Exclude []string `toml:"exclude"`
	} `toml:"job"`
}

func mergeOverlay(cfg *Config, src []byte, file string, env Env) error {
	var raw rawOverlay
	if err := decodeStrict(src, file, &raw); err != nil {
		return err
	}
	v := &validator{file: file, src: src, home: env.Home}
	for i, oj := range raw.Job {
		if oj.Name == nil {
			return v.fail("job", i, "name", "overlay job needs a name")
		}
		var job *Job
		for k := range cfg.Jobs {
			if cfg.Jobs[k].Name == *oj.Name {
				job = &cfg.Jobs[k]
			}
		}
		if job == nil {
			// The job was removed from the main file: skip its entries instead
			// of failing every backup, and report it.
			cfg.OverlayOrphans = append(cfg.OverlayOrphans, *oj.Name)
			continue
		}
		for _, p := range oj.Include {
			e, err := ExpandHome(p, env.Home)
			if err != nil || !isAbs(e) || strings.ContainsRune(e, 0) {
				return v.fail("job", i, "include", "include %q must be absolute or start with ~/", p)
			}
			if n := len(job.Paths); len(appendUnique(job.Paths, e)) > n {
				job.OverlayPaths = append(job.OverlayPaths, e)
			}
			job.Paths = appendUnique(job.Paths, e)
		}
		for _, p := range oj.Exclude {
			if p == "" || strings.ContainsRune(p, 0) {
				return v.fail("job", i, "exclude", "exclusion patterns must be non-empty")
			}
			job.Exclude = appendUnique(job.Exclude, p)
		}
	}
	return nil
}

func appendUnique(list []string, s string) []string {
	for _, x := range list {
		if x == s {
			return list
		}
	}
	return append(list, s)
}

// String is a one-line summary useful in logs (never includes secrets).
func (c *Config) String() string {
	return fmt.Sprintf("config(%s: %d jobs, repo %s)", c.Source, len(c.Jobs), c.Destination.RepoURL())
}
