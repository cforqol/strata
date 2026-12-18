// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"sort"

	"github.com/cforqol/strata/internal/core"
)

const compareUsage = `usage: strata compare [-L N] SEL_A SEL_B [PATH]

Lists what differs between two snapshots under PATH (default: everything), to N folder levels (default 64):
  + added in SEL_B   - only in SEL_A   ~ content or type changed
SEL is a snapshot selector (@latest, @2024-11-20, @~3d, or a name). Contents are not read: files count as
changed when their size, modification time or type differ.
`

// diffEntry is one difference between two snapshots.
type diffEntry struct {
	Path   string `json:"path"`
	Change string `json:"change"` // added, removed, changed
	Kind   string `json:"kind"`
}

// diffNodes compares two path-keyed listings.
func diffNodes(a, b []core.Node) []diffEntry {
	am := make(map[string]core.Node, len(a))
	for _, n := range a {
		am[n.Path] = n
	}
	bm := make(map[string]core.Node, len(b))
	for _, n := range b {
		bm[n.Path] = n
	}
	var out []diffEntry
	for p, n := range am {
		m, ok := bm[p]
		switch {
		case !ok:
			out = append(out, diffEntry{p, "removed", string(n.Kind)})
		case n.Kind != m.Kind || (n.Kind == core.KindFile && (n.Size != m.Size || !n.MTime.Equal(m.MTime))) || n.LinkTarget != m.LinkTarget:
			out = append(out, diffEntry{p, "changed", string(m.Kind)})
		}
	}
	for p, m := range bm {
		if _, ok := am[p]; !ok {
			out = append(out, diffEntry{p, "added", string(m.Kind)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// compareCmd is `strata compare`: a read-only diff of two snapshots.
func (a *App) compareCmd(ctx context.Context, b Backend, args []string) int {
	fs := flag.NewFlagSet("compare", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	fs.Usage = func() {}
	depth := fs.Int("L", 64, "folder levels")
	if err := fs.Parse(args); err != nil || fs.NArg() < 2 || fs.NArg() > 3 || *depth < 1 || *depth > 64 {
		_, _ = fmt.Fprint(a.Err, compareUsage)
		return ExitConfig
	}
	env := a.selectorEnv()
	snA, err := core.SelectSnapshot(ctx, b, fs.Arg(0), env)
	if err != nil {
		return a.failCode(err)
	}
	snB, err := core.SelectSnapshot(ctx, b, fs.Arg(1), env)
	if err != nil {
		return a.failCode(err)
	}
	p := fs.Arg(2)
	var lists [2][]core.Node
	for i, sn := range []core.Snapshot{snA, snB} {
		root, err := b.Resolve(ctx, sn.Name, p)
		if err != nil {
			return a.lookupFailure(ctx, b, sn, p, err)
		}
		if lists[i], err = b.Subtree(ctx, sn.Name, root.Path, *depth); err != nil {
			if errors.Is(err, core.ErrTooLarge) {
				a.fail(err)
				_, _ = fmt.Fprintln(a.Err, "hint: compare a smaller folder (give a PATH) or fewer levels (-L)")
				return ExitConfig
			}
			return a.lookupFailure(ctx, b, sn, p, err)
		}
	}
	d := diffNodes(lists[0], lists[1])
	if a.json {
		return a.emitJSON("compare", map[string]any{"a": snA.Name, "b": snB.Name, "path": p, "differences": nonNilDiff(d)})
	}
	for _, e := range d {
		mark := map[string]string{"added": "+", "removed": "-", "changed": "~"}[e.Change]
		_, _ = fmt.Fprintf(a.Out, "%s %s\n", mark, sanitizeName(e.Path))
	}
	_, _ = fmt.Fprintf(a.Out, "%d difference(s) between %s and %s.\n", len(d), sanitizeName(snA.Name), sanitizeName(snB.Name))
	return ExitOK
}

func nonNilDiff(d []diffEntry) []diffEntry {
	if d == nil {
		return []diffEntry{}
	}
	return d
}

// wakeCmd is `strata wake`: wake the destination and wait until it answers.
func (a *App) wakeCmd(ctx context.Context, _ Backend, args []string) int {
	if len(args) != 0 {
		_, _ = fmt.Fprintln(a.Err, "usage: strata wake")
		return ExitConfig
	}
	cfg := a.cur.Config
	if cfg == nil {
		a.fail(fmt.Errorf("wake needs the configuration file (it names the destination and how to wake it)"))
		return ExitConfig
	}
	av, err := a.availability(cfg.Destination)
	if err != nil {
		return a.failCode(err)
	}
	if err := av.Ensure(ctx); err != nil {
		return a.failCode(err)
	}
	if a.json {
		return a.emitJSON("wake", map[string]any{"awake": true})
	}
	_, _ = fmt.Fprintln(a.Out, "The destination is awake.")
	return ExitOK
}
