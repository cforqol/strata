// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"

	"github.com/cforqol/strata/internal/adapter"
)

// MaxSubtreeNodes bounds how many nodes Subtree keeps, so a tree view of a
// huge directory fails with a clear error instead of exhausting memory.
var MaxSubtreeNodes = 200_000

// ErrTooLarge means a result would exceed its bound; use a smaller depth.
var ErrTooLarge = errors.New("too many entries")

// Subtree returns the descendants of the directory at path, to maxDepth levels
// (1 means the same as Children), sorted so every directory is followed by its
// contents. Directories the archive only implies are synthesized.
func (d *Direct) Subtree(ctx context.Context, snapshot, raw string, maxDepth int) ([]Node, error) {
	p, err := NormalizePath(raw)
	if err != nil {
		return nil, &PathError{Snapshot: snapshot, Path: raw, Err: err}
	}
	if maxDepth < 1 {
		maxDepth = 1
	}
	var self *Node
	nodes := map[string]Node{}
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
		parts := strings.Split(rel, "/")
		for i := 1; i <= len(parts) && i <= maxDepth; i++ {
			sub := strings.Join(parts[:i], "/")
			full := sub
			if p != "" {
				full = p + "/" + sub
			}
			if i == len(parts) {
				nodes[full] = toNode(e)
			} else if _, ok := nodes[full]; !ok {
				nodes[full] = implicitDir(full)
			}
		}
		if len(nodes) > MaxSubtreeNodes {
			return ErrTooLarge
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
	out := make([]Node, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return pathLess(out[i].Path, out[j].Path) })
	return out, nil
}

// pathLess orders paths component by component so a directory sorts directly
// before its contents regardless of characters such as "-" or " " in names.
func pathLess(a, b string) bool {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	for i := 0; i < len(as) && i < len(bs); i++ {
		if as[i] != bs[i] {
			return as[i] < bs[i]
		}
	}
	return len(as) < len(bs)
}

// VersionList is the result of Versions.
type VersionList struct {
	Versions []Version // newest snapshot first
	Searched int       // snapshots examined
	Total    int       // snapshots in the repository
}

// versionProbes bounds concurrent borg processes in Versions.
const versionProbes = 4

// Versions lists the path across the limit newest snapshots (limit <= 0 means
// all), newest first. The direct implementation probes snapshots one borg
// process at a time (four at once), so callers bound limit; the index makes it instant.
func (d *Direct) Versions(ctx context.Context, raw string, limit int) (VersionList, error) {
	p, err := NormalizePath(raw)
	if err != nil {
		return VersionList{}, &PathError{Path: raw, Err: err}
	}
	snaps, err := d.Snapshots(ctx)
	if err != nil {
		return VersionList{}, err
	}
	res := VersionList{Total: len(snaps)}
	if limit > 0 && len(snaps) > limit {
		snaps = snaps[:limit]
	}
	res.Searched = len(snaps)
	nodes := make([]*Node, len(snaps))
	errs := make([]error, len(snaps))
	sem := make(chan struct{}, versionProbes)
	var wg sync.WaitGroup
	for i := range snaps {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			n, err := d.Resolve(ctx, snaps[i].Name, p)
			switch {
			case err == nil:
				nodes[i] = &n
			case !errors.Is(err, ErrPathNotFound):
				errs[i] = err
			}
		}(i)
	}
	wg.Wait()
	for i := range snaps {
		if errs[i] != nil {
			return VersionList{}, errs[i]
		}
		if nodes[i] != nil {
			res.Versions = append(res.Versions, Version{Snapshot: snaps[i], Node: *nodes[i]})
		}
	}
	return res, nil
}
