// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/cforqol/strata/internal/config"
)

const editUsage = `usage: strata add [--job NAME] PATH...        protect another folder, starting with the next snapshot
       strata add [--job NAME] --exclude PATTERN...  skip a pattern from now on
       strata rm  [--job NAME] PATH...        stop protecting a path in future snapshots (history is kept)
       strata rm  [--job NAME] --exclude PATTERN...  take back an exclusion made with add --exclude

Your configuration file is never modified: the changes live in a separate plain-text overlay file.
--job is only needed when the configuration defines more than one job.
`

// editError marks a mistake in the request, as opposed to a failure to store it.
type editError struct{ error }

func (e *editError) Unwrap() error { return e.error }

type editChange struct {
	Path   string `json:"path"`
	Action string `json:"action"`
}

func (a *App) overlayPath() string {
	if a.OverlayPath != nil {
		return a.OverlayPath()
	}
	return config.DefaultEnv().OverlayPath()
}

// editCmd is `strata add` and `strata rm` (plan 9.1, 10.1). It needs no
// repository: it edits the stage layer, the tool-owned overlay.
func (a *App) editCmd(verb, cfgPath string, args []string) int {
	fs := flag.NewFlagSet(verb, flag.ContinueOnError)
	fs.SetOutput(a.Err)
	fs.Usage = func() {}
	jobName := fs.String("job", "", "")
	patterns := fs.Bool("exclude", false, "")
	if err := fs.Parse(args); err != nil || fs.NArg() == 0 {
		_, _ = fmt.Fprint(a.Err, editUsage)
		return ExitConfig
	}
	cfg, err := a.LoadConfig(cfgPath)
	if err != nil {
		return a.failCode(err)
	}
	job, err := pickJob(cfg, *jobName)
	if err != nil {
		a.fail(err)
		return ExitConfig
	}
	home := a.Getenv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	cwd, _ := os.Getwd()
	var changes []editChange
	err = config.EditOverlay(a.overlayPath(), func(o *config.Overlay) error {
		oj := o.Job(job.Name, true)
		for _, arg := range fs.Args() {
			var c editChange
			var err error
			switch {
			case *patterns:
				c, err = editPattern(verb, oj, job, arg)
			default:
				var p string
				if p, err = config.NormalizePath(arg, home, cwd); err == nil {
					c, err = a.editPath(verb, oj, job, p)
				}
			}
			if err != nil {
				return &editError{fmt.Errorf("%s: %w", arg, err)}
			}
			changes = append(changes, c)
		}
		return nil
	})
	var ee *editError
	if errors.As(err, &ee) {
		a.fail(err)
		return ExitConfig
	}
	if err != nil {
		return a.failCode(err)
	}
	if a.json {
		return a.emitJSON(verb, map[string]any{"job": job.Name, "changes": changes, "overlay": a.overlayPath()})
	}
	for _, c := range changes {
		_, _ = fmt.Fprintf(a.Out, "%s: %s %s\n", job.Name, c.Action, sanitizeName(c.Path))
	}
	_, _ = fmt.Fprintln(a.Out, "Takes effect with the next snapshot (strata run). Existing snapshots are not changed.")
	return ExitOK
}

func pickJob(cfg *config.Config, name string) (config.Job, error) {
	switch {
	case name != "":
		for _, j := range cfg.Jobs {
			if j.Name == name {
				return j, nil
			}
		}
		return config.Job{}, fmt.Errorf("no job named %q in the configuration", name)
	case len(cfg.Jobs) == 1:
		return cfg.Jobs[0], nil
	case len(cfg.Jobs) == 0:
		return config.Job{}, errors.New("the configuration defines no job; add a [[job]] section to your configuration file first")
	}
	var names []string
	for _, j := range cfg.Jobs {
		names = append(names, j.Name)
	}
	return config.Job{}, fmt.Errorf("several jobs are configured (%s): choose one with --job", strings.Join(names, ", "))
}

func indexOf(list []string, s string) int {
	for i, x := range list {
		if x == s {
			return i
		}
	}
	return -1
}

func without(list []string, i int) []string {
	return append(append([]string{}, list[:i]...), list[i+1:]...)
}

// covers reports whether p is one of the includes or lies beneath one.
func covers(includes []string, p string) bool {
	for _, q := range includes {
		if p == q || strings.HasPrefix(p, strings.TrimSuffix(q, "/")+"/") {
			return true
		}
	}
	return false
}

// mainPaths are the includes the user's own file defines.
func mainPaths(job config.Job) []string {
	var out []string
	for _, p := range job.Paths {
		if indexOf(job.OverlayPaths, p) < 0 {
			out = append(out, filepath.Clean(p))
		}
	}
	return out
}

// escapeGlob makes a literal path match literally as an exclusion pattern,
// which the engine reads as a glob: a folder called "[x]" must not turn into
// a character class that matches something else.
func escapeGlob(p string) string {
	var b strings.Builder
	for _, r := range p {
		switch r {
		case '*', '?', '[':
			b.WriteString("[" + string(r) + "]")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (a *App) editPath(verb string, oj *config.OverlayJob, job config.Job, p string) (editChange, error) {
	main := mainPaths(job)
	ex := escapeGlob(p) // how p appears in the exclusion list
	switch verb {
	case "add":
		if _, err := os.Lstat(p); err != nil {
			_, _ = fmt.Fprintf(a.Err, "strata: warning: %s does not exist right now; it is added anyway\n", sanitizeName(p))
		}
		reincluded := false
		if i := indexOf(oj.Exclude, ex); i >= 0 {
			oj.Exclude = without(oj.Exclude, i)
			reincluded = true
		}
		if covers(append(append([]string{}, main...), oj.Include...), p) {
			if reincluded {
				return editChange{p, "protects again"}, nil
			}
			return editChange{p, "already protects"}, nil
		}
		oj.Include = append(oj.Include, p)
		return editChange{p, "now protects"}, nil
	default: // rm
		wasOverlay := false
		if i := indexOf(oj.Include, p); i >= 0 {
			oj.Include = without(oj.Include, i)
			wasOverlay = true
		}
		if covers(append(append([]string{}, main...), oj.Include...), p) {
			if indexOf(oj.Exclude, ex) >= 0 {
				return editChange{p, "already does not protect"}, nil
			}
			oj.Exclude = append(oj.Exclude, ex)
			return editChange{p, "no longer protects"}, nil
		}
		if wasOverlay {
			return editChange{p, "no longer protects"}, nil
		}
		if indexOf(oj.Exclude, ex) >= 0 {
			return editChange{p, "already does not protect"}, nil
		}
		return editChange{}, errors.New("not protected by this job, so there is nothing to remove")
	}
}

func editPattern(verb string, oj *config.OverlayJob, job config.Job, pat string) (editChange, error) {
	if pat == "" || strings.ContainsRune(pat, 0) {
		return editChange{}, errors.New("exclusion patterns must be non-empty")
	}
	i := indexOf(oj.Exclude, pat)
	if verb == "add" {
		if i >= 0 || indexOf(job.Exclude, pat) >= 0 {
			return editChange{pat, "already excludes"}, nil
		}
		oj.Exclude = append(oj.Exclude, pat)
		return editChange{pat, "now excludes"}, nil
	}
	if i >= 0 {
		oj.Exclude = without(oj.Exclude, i)
		return editChange{pat, "no longer excludes"}, nil
	}
	if indexOf(job.Exclude, pat) >= 0 {
		return editChange{}, errors.New("this exclusion comes from your configuration file; edit it there")
	}
	return editChange{}, errors.New("no such exclusion")
}
