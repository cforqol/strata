// SPDX-License-Identifier: AGPL-3.0-or-later

package index

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"time"

	"github.com/cforqol/strata/internal/core"
)

const nodeCols = `p.path, p.basename, v.kind, v.size, v.mtime, v.mode, v.user, v.grp, v.link, v.hardlink, v.implicit`

type scanner interface{ Scan(dest ...any) error }

func scanNode(r scanner) (core.Node, error) {
	var n core.Node
	var kind string
	var mt int64
	var imp int
	if err := r.Scan(&n.Path, &n.Name, &kind, &n.Size, &mt, &n.Mode, &n.User, &n.Group, &n.LinkTarget, &n.HardlinkOf, &imp); err != nil {
		return core.Node{}, err
	}
	n.Kind = core.Kind(kind)
	n.Implicit = imp == 1
	if mt != 0 {
		n.MTime = time.Unix(0, mt).UTC()
	}
	if n.Path == "" {
		n.Name = ""
	}
	return n, nil
}

func (s *Store) snapID(ctx context.Context, name string) (int64, bool) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT id FROM snapshots WHERE name=? AND status=?`, name, statusComplete).Scan(&id)
	return id, err == nil
}

// Resolve returns the node at path in an indexed snapshot (core.FS semantics).
func (s *Store) Resolve(ctx context.Context, snapshot, raw string) (core.Node, error) {
	p, err := core.NormalizePath(raw)
	if err != nil {
		return core.Node{}, &core.PathError{Snapshot: snapshot, Path: raw, Err: err}
	}
	sid, ok := s.snapID(ctx, snapshot)
	if !ok {
		return core.Node{}, ErrNotIndexed
	}
	n, err := scanNode(s.db.QueryRowContext(ctx, `SELECT `+nodeCols+` FROM versions v JOIN paths p ON p.id=v.path_id WHERE v.snap_id=? AND p.path=?`, sid, p))
	if errors.Is(err, sql.ErrNoRows) {
		return core.Node{}, &core.PathError{Snapshot: snapshot, Path: p, Err: core.ErrPathNotFound}
	}
	return n, err
}

// ErrNotIndexed means the snapshot is not (completely) in the index; callers
// answer from the repository instead.
var ErrNotIndexed = errors.New("snapshot not indexed")

// Children returns the direct children of the directory at path, sorted by name.
func (s *Store) Children(ctx context.Context, snapshot, raw string) ([]core.Node, error) {
	p, err := core.NormalizePath(raw)
	if err != nil {
		return nil, &core.PathError{Snapshot: snapshot, Path: raw, Err: err}
	}
	self, err := s.Resolve(ctx, snapshot, p)
	if err != nil {
		return nil, err
	}
	if self.Kind != core.KindDir {
		return nil, &core.PathError{Snapshot: snapshot, Path: p, Err: core.ErrNotDir}
	}
	sid, _ := s.snapID(ctx, snapshot)
	rows, err := s.db.QueryContext(ctx, `SELECT `+nodeCols+` FROM paths p
		JOIN versions v ON v.path_id=p.id AND v.snap_id=?
		WHERE p.parent=? AND p.path<>'' ORDER BY p.basename`, sid, p)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []core.Node{}
	for rows.Next() {
		n, err := scanNode(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Subtree mirrors core.FS.Subtree from the index.
func (s *Store) Subtree(ctx context.Context, snapshot, raw string, maxDepth int) ([]core.Node, error) {
	if maxDepth < 1 {
		maxDepth = 1
	}
	p, err := core.NormalizePath(raw)
	if err != nil {
		return nil, &core.PathError{Snapshot: snapshot, Path: raw, Err: err}
	}
	var out []core.Node
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		kids, err := s.Children(ctx, snapshot, dir)
		if err != nil {
			return err
		}
		for _, k := range kids {
			out = append(out, k)
			if len(out) > core.MaxSubtreeNodes {
				return core.ErrTooLarge
			}
			if k.Kind == core.KindDir && depth < maxDepth {
				if err := walk(k.Path, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(p, 1); err != nil {
		return nil, err
	}
	return out, nil
}

// Versions lists path across the named snapshots (all must be indexed),
// newest first.
func (s *Store) Versions(ctx context.Context, raw string, snaps []core.Snapshot) ([]core.Version, error) {
	p, err := core.NormalizePath(raw)
	if err != nil {
		return nil, &core.PathError{Path: raw, Err: err}
	}
	byName := map[string]core.Snapshot{}
	for _, sn := range snaps {
		byName[sn.Name] = sn
	}
	rows, err := s.db.QueryContext(ctx, `SELECT s.name, `+nodeCols+` FROM versions v
		JOIN paths p ON p.id=v.path_id JOIN snapshots s ON s.id=v.snap_id
		WHERE p.path=? AND s.status=?`, p, statusComplete)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []core.Version
	for rows.Next() {
		var name string
		var n core.Node
		var kind string
		var mt int64
		var imp int
		if err := rows.Scan(&name, &n.Path, &n.Name, &kind, &n.Size, &mt, &n.Mode, &n.User, &n.Group, &n.LinkTarget, &n.HardlinkOf, &imp); err != nil {
			return nil, err
		}
		sn, ok := byName[name]
		if !ok {
			continue
		}
		n.Kind, n.Implicit = core.Kind(kind), imp == 1
		if mt != 0 {
			n.MTime = time.Unix(0, mt).UTC()
		}
		if n.Path == "" {
			n.Name = ""
		}
		out = append(out, core.Version{Snapshot: sn, Node: n})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Snapshot.NewerThan(out[j].Snapshot) })
	return out, nil
}
