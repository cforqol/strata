// SPDX-License-Identifier: AGPL-3.0-or-later

package index

import (
	"context"
	"sort"

	"github.com/cforqol/strata/internal/core"
)

// HistoryEntry is one event of a path's life across snapshots.
type HistoryEntry struct {
	Snapshot core.Snapshot
	Node     core.Node // zero when the path is absent (Change is Removed)
	Change   core.ChangeKind
	// Unchanged is true for a snapshot that holds the same version (size and
	// modification time) as the previous one; Change is empty then.
	Unchanged bool
}

// History is every version of a path, including the snapshot where it vanished.
type History struct {
	Entries   []HistoryEntry // newest first
	Unindexed []string       // snapshots the history does not cover
}

// History derives the life of path from the index: for each indexed snapshot
// in time order the path is present (added, modified or unchanged) or has
// just vanished (removed). Snapshots before its first appearance and after
// its disappearance are not listed.
func (s *Store) History(ctx context.Context, raw string, repo []core.Snapshot) (History, error) {
	drift, err := s.Drift(ctx, repo)
	if err != nil {
		return History{}, err
	}
	var h History
	skip := map[string]bool{}
	for _, sn := range drift.Unindexed {
		h.Unindexed = append(h.Unindexed, sn.Name)
		skip[sn.Name] = true
	}
	var snaps []core.Snapshot
	for _, sn := range repo {
		if !skip[sn.Name] {
			snaps = append(snaps, sn)
		}
	}
	vs, err := s.Versions(ctx, raw, snaps)
	if err != nil {
		return History{}, err
	}
	present := map[string]core.Node{}
	for _, v := range vs {
		present[v.Snapshot.Name] = v.Node
	}
	sort.Slice(snaps, func(i, j int) bool { return snaps[j].NewerThan(snaps[i]) }) // oldest first
	var prev *core.Node
	var out []HistoryEntry
	for _, sn := range snaps {
		n, ok := present[sn.Name]
		switch {
		case ok && prev == nil:
			out = append(out, HistoryEntry{Snapshot: sn, Node: n, Change: core.Added})
		case ok && prev.Size == n.Size && prev.MTime.Equal(n.MTime) && prev.Kind == n.Kind:
			out = append(out, HistoryEntry{Snapshot: sn, Node: n, Unchanged: true})
		case ok:
			out = append(out, HistoryEntry{Snapshot: sn, Node: n, Change: core.Modified})
		case prev != nil:
			out = append(out, HistoryEntry{Snapshot: sn, Change: core.Removed})
		}
		if ok {
			nn := n
			prev = &nn
		} else {
			prev = nil
		}
	}
	for i := len(out) - 1; i >= 0; i-- {
		h.Entries = append(h.Entries, out[i])
	}
	return h, nil
}
