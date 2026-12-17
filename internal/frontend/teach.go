// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cforqol/strata/internal/core"
)

// teachProbeLimit bounds how many of the newest snapshots a failed lookup
// examines; the direct core costs one borg process per snapshot (the index
// makes this unbounded later).
const teachProbeLimit = 40

// shellQuote quotes s for display in a command the user can paste.
func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789@%+=:,./_-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// lookupFailure reports a failed lookup. A path that is missing from the
// snapshot teaches (plan 7.5): which snapshot was searched, how many earlier
// ones contain the path, each with size and time, and the exact command that
// retrieves it. Other errors take the normal route.
func (a *App) lookupFailure(ctx context.Context, b Backend, sn core.Snapshot, path string, err error) int {
	if !errors.Is(err, core.ErrPathNotFound) {
		return a.failCode(err)
	}
	norm, nerr := core.NormalizePath(path)
	if nerr != nil {
		return a.failCode(err)
	}
	where := "/" + norm
	_, _ = fmt.Fprintf(a.Err, "strata: %s was not found in snapshot %s (%s).\n", sanitizeName(where), sanitizeName(sn.Name), a.stamp(sn.Time))
	vl, verr := b.Versions(ctx, norm, teachProbeLimit)
	if verr != nil {
		_, _ = fmt.Fprintf(a.Err, "(could not search other snapshots: %s)\n", sanitizeText(verr.Error()))
		return ExitNotFound
	}
	var earlier, later []core.Version
	for _, v := range vl.Versions {
		switch {
		case v.Snapshot.Name == sn.Name:
		case sn.NewerThan(v.Snapshot):
			earlier = append(earlier, v)
		default:
			later = append(later, v)
		}
	}
	a.listVersions(fmt.Sprintf("It exists in %d earlier snapshot%s:", len(earlier), plural(len(earlier))), earlier)
	a.listVersions(fmt.Sprintf("It also exists in %d later snapshot%s:", len(later), plural(len(later))), later)
	switch {
	case len(earlier)+len(later) == 0:
		_, _ = fmt.Fprintf(a.Err, "No other snapshot contains it (searched the newest %d of %d).\n", vl.Searched, vl.Total)
		if vl.Searched < vl.Total {
			_, _ = fmt.Fprintln(a.Err, "Older snapshots were not searched; the index (coming in 0.3.0) searches them all.")
		}
	default:
		best := earlier
		if len(best) == 0 {
			best = later
		}
		v := best[0]
		sel := shellQuote("@=" + v.Snapshot.Name)
		_, _ = fmt.Fprintln(a.Err, "To retrieve the most recent copy:")
		_, _ = fmt.Fprintf(a.Err, "  strata get -s %s %s DEST\n", sel, shellQuote("/"+norm))
		if v.Node.Kind == core.KindFile {
			_, _ = fmt.Fprintf(a.Err, "  strata cat -s %s %s > FILE\n", sel, shellQuote("/"+norm))
		}
	}
	return ExitNotFound
}

func (a *App) listVersions(title string, vs []core.Version) {
	if len(vs) == 0 {
		return
	}
	_, _ = fmt.Fprintln(a.Err, title)
	for _, v := range vs {
		size := humanSize(v.Node.Size)
		if v.Node.Kind == core.KindDir {
			size = "directory"
		}
		_, _ = fmt.Fprintf(a.Err, "  %-24s %s  %s\n", sanitizeName(v.Snapshot.Name), a.stamp(v.Snapshot.Time), size)
	}
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
