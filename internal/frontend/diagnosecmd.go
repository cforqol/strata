// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/cforqol/strata/internal/policy"
)

// finding is one line of the diagnosis: what was seen and, when a maintenance
// command helps, which one (plan 7.1: hidden verbs are surfaced here, when relevant).
type finding struct {
	Area   string `json:"area"`
	Status string `json:"status"` // ok, warn, fail
	Detail string `json:"detail"`
	Hint   string `json:"hint,omitempty"`
}

// diagnoseCmd is `strata diagnose`: read-only checks across the repository,
// the index, the run record, verification and the schedule.
func (a *App) diagnoseCmd(ctx context.Context, b Backend, args []string) int {
	if len(args) != 0 {
		_, _ = fmt.Fprintln(a.Err, "usage: strata diagnose")
		return ExitConfig
	}
	var fs []finding
	add := func(area, status, detail, hint string) { fs = append(fs, finding{area, status, detail, hint}) }

	snaps, err := b.Snapshots(ctx)
	switch {
	case err != nil:
		add("repository", "fail", policy.Excerpt(err.Error()), "strata verify --structure")
	case len(snaps) == 0:
		add("repository", "warn", "reachable, but holds no snapshots", "strata run")
	default:
		add("repository", "ok", fmt.Sprintf("%d snapshot(s); newest %s ago", len(snaps), age(a.Now().Sub(snaps[0].Time))), "")
	}

	if ib, ok := b.(indexed); ok && ib.IndexFS() != nil && err == nil {
		if d, derr := ib.IndexFS().Store().Drift(ctx, snaps); derr != nil {
			add("index", "warn", "cannot be read: "+policy.Excerpt(derr.Error()), "strata index --rebuild")
		} else if d.Clean() {
			add("index", "ok", fmt.Sprintf("all %d snapshot(s) indexed", d.TotalInRepo), "")
		} else {
			add("index", "warn", fmt.Sprintf("drift: %d unindexed, %d vanished, %d rewritten", len(d.Unindexed), len(d.Vanished), len(d.Rewritten)),
				"strata index --rebuild")
		}
	} else if err == nil {
		add("index", "warn", "disabled or unavailable", "strata index --status")
	}

	if a.cur.StatePath != "" {
		store := policy.StateStore{Path: a.cur.StatePath}
		st, serr := store.Load()
		if serr != nil {
			add("run record", "warn", "unreadable; it will be rewritten by the next run", "strata run")
		}
		for _, j := range st.Sorted() {
			switch {
			case j.Result == policy.ResultFailed:
				add("job "+j.Job, "fail", "last attempt failed: "+j.Error, "strata run --job "+j.Job)
			case j.LastSuccess.IsZero():
				add("job "+j.Job, "warn", "never succeeded", "strata run --job "+j.Job)
			case a.Now().Sub(j.LastSuccess) > 3*24*time.Hour:
				add("job "+j.Job, "warn", "last success "+age(a.Now().Sub(j.LastSuccess)), "strata schedule install")
			default:
				add("job "+j.Job, "ok", "last success "+age(a.Now().Sub(j.LastSuccess)), "")
			}
		}
		for _, t := range []policy.Tier{policy.TierStructure, policy.TierFull, policy.TierDrill} {
			v := st.Verify[string(t)]
			switch {
			case v.Result == policy.ResultFailed:
				add("verify "+string(t), "fail", "last run failed: "+v.Error, "strata verify --"+flagFor(t))
			case v.LastRun.IsZero():
				add("verify "+string(t), "warn", "never run", "strata verify --"+flagFor(t))
			case a.Now().Sub(v.LastRun) >= policy.Cadence[t]:
				add("verify "+string(t), "warn", "overdue: last run "+age(a.Now().Sub(v.LastRun)), "strata verify --due")
			default:
				add("verify "+string(t), "ok", "last run "+age(a.Now().Sub(v.LastRun)), "")
			}
		}
	}

	if dir := a.unitDir(); dir != "" {
		if _, serr := os.Stat(filepath.Join(dir, policy.RunUnit+".timer")); serr != nil {
			add("schedule", "warn", "no timer installed: backups run only when you start them", "strata schedule install")
		} else {
			add("schedule", "ok", "timers installed", "")
		}
	}

	code := ExitOK
	for _, f := range fs {
		if f.Status == "fail" {
			code = ExitRepo
		}
	}
	if a.json {
		if c := a.emitJSON("diagnose", map[string]any{"findings": fs, "exit_code": code}); c != ExitOK {
			return c
		}
		return code
	}
	for _, f := range fs {
		mark := map[string]string{"ok": "ok  ", "warn": "warn", "fail": "FAIL"}[f.Status]
		_, _ = fmt.Fprintf(a.Out, "%s  %-18s %s\n", mark, sanitizeName(f.Area), sanitizeName(f.Detail))
		if f.Hint != "" {
			_, _ = fmt.Fprintf(a.Out, "      try: %s\n", f.Hint)
		}
	}
	return code
}

func flagFor(t policy.Tier) string { return string(t) }
