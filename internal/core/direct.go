// SPDX-License-Identifier: AGPL-3.0-or-later

// Package core is the virtual filesystem over a Borg repository (plan 3.1):
// snapshots, nodes, versions and byte streams. It is complete and mandatory,
// works on any repository with no configuration, and knows nothing about jobs,
// schedules or the interface. It must never import the policy layer; an
// architectural test enforces this (docs/adr/0002-layered-architecture.md).
package core

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path"
	"sort"
	"strings"

	"github.com/cforqol/strata/internal/adapter"
)

// Source is what the direct implementation needs from the adapter;
// *adapter.Client satisfies it.
type Source interface {
	ListArchives(ctx context.Context) (adapter.Listing, error)
	WalkEntries(ctx context.Context, archive, prefix string, fn func(adapter.Entry) error) error
	Extract(ctx context.Context, archive, path string) (io.ReadCloser, error)
}

// Direct queries the repository each time: always correct, no state (plan 4.3).
type Direct struct {
	src Source
	log *slog.Logger
}

var _ FS = (*Direct)(nil)

// NewDirect returns the direct implementation over src. log may be nil.
func NewDirect(src Source, log *slog.Logger) *Direct {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Direct{src: src, log: log.With("component", "core")}
}

// Repository returns the repository identity.
func (d *Direct) Repository(ctx context.Context) (Repository, error) {
	l, err := d.src.ListArchives(ctx)
	if err != nil {
		return Repository{}, err
	}
	return Repository(l.Repo), nil
}

// Snapshots implements FS: newest first, ties broken by name for determinism.
func (d *Direct) Snapshots(ctx context.Context) ([]Snapshot, error) {
	l, err := d.src.ListArchives(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Snapshot, len(l.Archives))
	for i, a := range l.Archives {
		out[i] = Snapshot{Name: a.Name, ID: a.ID, Time: a.Time}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Time.Equal(out[j].Time) {
			return out[i].Time.After(out[j].Time)
		}
		return out[i].Name > out[j].Name
	})
	d.log.Debug("listed snapshots", "count", len(out))
	return out, nil
}

func toNode(e adapter.Entry) Node {
	n := Node{
		Path: e.Path, Name: path.Base(e.Path), Size: e.Size, MTime: e.MTime,
		Mode: e.Mode, User: e.User, Group: e.Group, LinkTarget: e.LinkTarget, HardlinkOf: e.HardlinkOf,
	}
	if e.Path == "" {
		n.Name = ""
	}
	switch e.Type {
	case adapter.NodeFile:
		n.Kind = KindFile
	case adapter.NodeDir:
		n.Kind = KindDir
	case adapter.NodeSymlink:
		n.Kind = KindSymlink
	default:
		n.Kind = KindOther
	}
	return n
}

func implicitDir(p string) Node {
	return Node{Path: p, Name: path.Base(p), Kind: KindDir, Implicit: true}
}

// errStop ends a walk early once the answer is known.
var errStop = errors.New("stop walk")

// Resolve implements FS. The walk stops at the first exact match; a directory
// that the archive only implies (it has descendants but no record) resolves to
// an implicit directory.
func (d *Direct) Resolve(ctx context.Context, snapshot, raw string) (Node, error) {
	p, err := NormalizePath(raw)
	if err != nil {
		return Node{}, &PathError{Snapshot: snapshot, Path: raw, Err: err}
	}
	var found *Node
	implied := false
	err = d.src.WalkEntries(ctx, snapshot, p, func(e adapter.Entry) error {
		if e.Path == p {
			n := toNode(e)
			found = &n
			return errStop
		}
		implied = true
		return nil
	})
	switch {
	case found != nil:
		return *found, nil
	case err != nil && !errors.Is(err, errStop):
		return Node{}, err
	case implied || p == "":
		return implicitDir(p), nil
	}
	return Node{}, &PathError{Snapshot: snapshot, Path: p, Err: ErrPathNotFound}
}

// Children implements FS. Only direct children are retained, so memory is
// bounded by the directory's width, not the subtree size. Missing directory
// records are synthesized so repositories made by other tools browse too.
func (d *Direct) Children(ctx context.Context, snapshot, raw string) ([]Node, error) {
	p, err := NormalizePath(raw)
	if err != nil {
		return nil, &PathError{Snapshot: snapshot, Path: raw, Err: err}
	}
	var self *Node
	kids := map[string]Node{}
	seen := false
	err = d.src.WalkEntries(ctx, snapshot, p, func(e adapter.Entry) error {
		seen = true
		if e.Path == p {
			n := toNode(e)
			self = &n
			return nil
		}
		rel := e.Path
		if p != "" {
			rel = strings.TrimPrefix(e.Path, p+"/")
		}
		first, rest, deeper := strings.Cut(rel, "/")
		childPath := first
		if p != "" {
			childPath = p + "/" + first
		}
		if !deeper || rest == "" {
			kids[first] = toNode(e)
		} else if _, ok := kids[first]; !ok {
			kids[first] = implicitDir(childPath)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if self != nil && self.Kind != KindDir {
		return nil, &PathError{Snapshot: snapshot, Path: p, Err: ErrNotDir}
	}
	if !seen && p != "" {
		return nil, &PathError{Snapshot: snapshot, Path: p, Err: ErrPathNotFound}
	}
	out := make([]Node, 0, len(kids))
	for _, n := range kids {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	d.log.Debug("listed children", "snapshot", snapshot, "count", len(out))
	return out, nil
}

// Open implements FS. The node is resolved first: borg treats the path as a
// subtree prefix and would silently emit nothing for a missing path or the
// concatenated contents of a directory.
func (d *Direct) Open(ctx context.Context, snapshot, raw string) (io.ReadCloser, error) {
	n, err := d.Resolve(ctx, snapshot, raw)
	if err != nil {
		return nil, err
	}
	if n.Kind != KindFile {
		return nil, &PathError{Snapshot: snapshot, Path: n.Path, Err: ErrNotFile}
	}
	d.log.Debug("open stream", "snapshot", snapshot, "size", n.Size)
	target := n.Path
	if n.HardlinkOf != "" {
		// borg stores the bytes with the first link only; extracting a further
		// link on its own would silently yield nothing.
		target = n.HardlinkOf
	}
	return d.src.Extract(ctx, snapshot, target)
}
