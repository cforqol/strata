// SPDX-License-Identifier: AGPL-3.0-or-later

package index

import (
	"context"

	"github.com/cforqol/strata/internal/core"
)

// strata are the size classes of the restore drill's sample (plan 16): a
// sample drawn evenly over sizes instead of over files, so a million tiny
// files cannot crowd out the few large ones.
var strata = []struct {
	Name     string
	Min, Max int64 // Min inclusive, Max exclusive; Max < 0 means unbounded
}{
	{"empty", 0, 1},
	{"small (<4 KiB)", 1, 4 << 10},
	{"medium (<1 MiB)", 4 << 10, 1 << 20},
	{"large (<64 MiB)", 1 << 20, 64 << 20},
	{"huge (>=64 MiB)", 64 << 20, -1},
}

// SampleItem is a file chosen for the drill.
type SampleItem struct {
	Stratum string
	Node    core.Node
}

// Sample picks up to perStratum regular files from every size class of an
// indexed snapshot. The choice is pseudo-random but fully determined by seed,
// so a drill is reproducible. Hardlinks that borg stores with their first
// link are skipped: their size is recorded as zero.
func (s *Store) Sample(ctx context.Context, snapshot string, perStratum int, seed int64) ([]SampleItem, error) {
	sid, ok := s.snapID(ctx, snapshot)
	if !ok {
		return nil, ErrNotIndexed
	}
	var out []SampleItem
	for _, st := range strata {
		max := st.Max
		if max < 0 {
			max = 1 << 62
		}
		rows, err := s.db.QueryContext(ctx, `SELECT `+nodeCols+` FROM versions v JOIN paths p ON p.id=v.path_id
			WHERE v.snap_id=? AND v.kind='file' AND v.hardlink='' AND v.size>=? AND v.size<?
			ORDER BY ((p.id + ?) * 2654435761) % 1000003, p.id LIMIT ?`, sid, st.Min, max, seed, perStratum)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			n, err := scanNode(rows)
			if err != nil {
				_ = rows.Close()
				return nil, err
			}
			out = append(out, SampleItem{Stratum: st.Name, Node: n})
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
