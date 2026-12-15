// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"flag"
	"fmt"
	"path"
	"strings"

	"github.com/cforqol/strata/internal/core"
)

const lsUsage = "usage: strata ls [-s SEL] [-l] [-H] [-t [-L DEPTH]] [PATH]\n"

// ls lists a folder in a snapshot: short, long (-l), tree (-t) or JSON.
func (a *App) ls(ctx context.Context, b Backend, args []string) int {
	fs := flag.NewFlagSet("ls", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	sel := fs.String("s", "", "snapshot selector")
	long := fs.Bool("l", false, "long format")
	human := fs.Bool("H", false, "human-readable sizes")
	tree := fs.Bool("t", false, "tree")
	depth := fs.Int("L", 3, "tree depth")
	if err := fs.Parse(args); err != nil || fs.NArg() > 1 || *depth < 1 || *depth > 64 {
		_, _ = fmt.Fprint(a.Err, lsUsage)
		return ExitConfig
	}
	p := fs.Arg(0)
	sn, err := core.SelectSnapshot(ctx, b, *sel, a.selectorEnv())
	if err != nil {
		return a.failCode(err)
	}
	node, err := b.Resolve(ctx, sn.Name, p)
	if err != nil {
		return a.lookupFailure(ctx, b, sn, p, err)
	}
	var nodes []core.Node
	switch {
	case node.Kind != core.KindDir:
		nodes = []core.Node{node}
	case *tree:
		nodes, err = b.Subtree(ctx, sn.Name, node.Path, *depth)
	default:
		nodes, err = b.Children(ctx, sn.Name, node.Path)
	}
	if err != nil {
		return a.lookupFailure(ctx, b, sn, p, err)
	}
	if a.json {
		return a.lsJSON(sn, node, nodes, *tree)
	}
	st := a.style()
	_, _ = fmt.Fprintln(a.Out, a.contextLine(st, sn, node.Path))
	switch {
	case *tree && node.Kind == core.KindDir:
		a.printTree(st, node, nodes)
	case *long:
		a.printLong(st, nodes, *human, node.Kind != core.KindDir)
	default:
		for _, n := range nodes {
			name := n.Name
			if node.Kind != core.KindDir {
				name = n.Path
			}
			_, _ = fmt.Fprintln(a.Out, a.decorate(st, n, sanitizeName(name)))
		}
	}
	return ExitOK
}

func (a *App) lsJSON(sn core.Snapshot, node core.Node, nodes []core.Node, tree bool) int {
	base := node.Path
	entries := make([]jsonNode, len(nodes))
	for i, n := range nodes {
		d := 0
		if tree {
			rel := strings.TrimPrefix(n.Path, base)
			d = strings.Count(strings.TrimPrefix(rel, "/"), "/") + 1
		}
		entries[i] = jsonOfNode(n, d)
	}
	return a.emitJSON("ls", map[string]any{"snapshot": jsonSnap(sn), "path": node.Path, "entries": entries})
}

// decorate adds the type marker (directory "/", symlink "@") and colour.
func (a *App) decorate(st style, n core.Node, name string) string {
	switch n.Kind {
	case core.KindDir:
		return st.paint("1;34", name+"/")
	case core.KindSymlink:
		return st.paint("36", name+"@")
	}
	return name
}

func modeOf(n core.Node) string {
	if n.Mode != "" {
		return n.Mode
	}
	if n.Kind == core.KindDir {
		return "d?????????"
	}
	return "??????????"
}

func (a *App) printLong(st style, nodes []core.Node, human, single bool) {
	size := func(n core.Node) string {
		switch {
		case n.Implicit:
			return "-"
		case human:
			return humanSize(n.Size)
		}
		return fmt.Sprint(n.Size)
	}
	sizeW := 1
	for _, n := range nodes {
		if l := len(size(n)); l > sizeW {
			sizeW = l
		}
	}
	const timeW = 16
	budget := 0
	if st.width > 0 {
		if budget = st.width - (10 + 1 + sizeW + 1 + timeW + 1); budget < 8 {
			budget = 8
		}
	}
	for _, n := range nodes {
		when := "-"
		if !n.MTime.IsZero() {
			when = n.MTime.In(a.loc()).Format("2006-01-02 15:04")
		}
		name := n.Name
		if single {
			name = n.Path
		}
		name = sanitizeName(name)
		switch {
		case n.Kind == core.KindSymlink && n.LinkTarget != "":
			name += " -> " + sanitizeName(n.LinkTarget)
		case n.HardlinkOf != "":
			name += " => " + sanitizeName(n.HardlinkOf)
		}
		name = truncate(name, budget)
		colored := name
		switch n.Kind {
		case core.KindDir:
			colored = st.paint("1;34", name)
		case core.KindSymlink:
			colored = st.paint("36", name)
		}
		_, _ = fmt.Fprintf(a.Out, "%-10s %*s %-*s %s\n", sanitizeName(modeOf(n)), sizeW, size(n), timeW, when, colored)
	}
}

// printTree draws nodes (sorted, directories before their contents) as a tree under root.
func (a *App) printTree(st style, root core.Node, nodes []core.Node) {
	kids := map[string][]core.Node{}
	for _, n := range nodes {
		parent := path.Dir(n.Path)
		if parent == "." {
			parent = ""
		}
		kids[parent] = append(kids[parent], n)
	}
	label := "/" + root.Path
	_, _ = fmt.Fprintln(a.Out, st.paint("1;34", sanitizeName(label)))
	var walk func(parent, prefix string)
	walk = func(parent, prefix string) {
		list := kids[parent]
		for i, n := range list {
			branch, next := "├── ", "│   "
			if i == len(list)-1 {
				branch, next = "└── ", "    "
			}
			name := a.decorate(st, n, sanitizeName(n.Name))
			if n.Kind == core.KindSymlink && n.LinkTarget != "" {
				name += " -> " + sanitizeName(n.LinkTarget)
			}
			_, _ = fmt.Fprintln(a.Out, prefix+branch+name)
			if n.Kind == core.KindDir {
				walk(n.Path, prefix+next)
			}
		}
	}
	walk(root.Path, "")
}
