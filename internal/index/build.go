// SPDX-License-Identifier: AGPL-3.0-or-later

package index

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/core"
)

// Source is what indexing needs from the adapter; *adapter.Client satisfies it.
type Source interface {
	WalkEntries(ctx context.Context, archive, prefix string, fn func(adapter.Entry) error) error
}

func kindOf(t adapter.NodeType) core.Kind {
	switch t {
	case adapter.NodeFile:
		return core.KindFile
	case adapter.NodeDir:
		return core.KindDir
	case adapter.NodeSymlink:
		return core.KindSymlink
	}
	return core.KindOther
}

func nanos(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

// batchRows is how many entries are staged before they are written; it bounds
// memory together with the directory set (files are never retained).
const batchRows = 2000

// builder inserts one snapshot inside a transaction. Entries are staged in a
// temporary table in batches and merged with set-based statements, which is
// much faster than one round trip per entry. Only the set of directory paths
// is kept in memory, never files, so memory is bounded by the directory count
// and the batch size, not the file count (plan 5.3, ticket 19).
type builder struct {
	tx      *sql.Tx
	snapID  int64
	dirs    map[string]bool
	rows    [][]any
	entries int64
}

func depthOf(p string) int {
	if p == "" {
		return 0
	}
	return strings.Count(p, "/") + 1
}

func parentOf(p string) string {
	if p == "" {
		return ""
	}
	pp := path.Dir(p)
	if pp == "." {
		return ""
	}
	return pp
}

func (b *builder) stage(ctx context.Context, n core.Node) error {
	imp := 0
	if n.Implicit {
		imp = 1
	}
	b.rows = append(b.rows, []any{n.Path, parentOf(n.Path), n.Name, depthOf(n.Path), string(n.Kind), n.Size, nanos(n.MTime),
		n.Mode, n.User, n.Group, n.LinkTarget, n.HardlinkOf, imp})
	if len(b.rows) >= batchRows {
		return b.flush(ctx)
	}
	return nil
}

// flush writes the staged rows. They travel as one JSON parameter and are
// unpacked by SQLite (json_each): the driver's cost grows with the number of
// bound parameters, so thousands of "?" per statement would dominate the run.
func (b *builder) flush(ctx context.Context) error {
	if len(b.rows) == 0 {
		return nil
	}
	doc, err := json.Marshal(b.rows)
	if err != nil {
		return err
	}
	if _, err := b.tx.ExecContext(ctx, `INSERT OR IGNORE INTO paths(path,parent,basename,kind,depth)
		SELECT json_extract(j.value,'$[0]'), json_extract(j.value,'$[1]'), json_extract(j.value,'$[2]'),
		       json_extract(j.value,'$[4]'), json_extract(j.value,'$[3]')
		FROM json_each(?) j ORDER BY j.key`, string(doc)); err != nil {
		return err
	}
	// Later rows win (an explicit record after an implicit one), hence the ordering.
	if _, err := b.tx.ExecContext(ctx, `INSERT OR REPLACE INTO versions(path_id,snap_id,kind,size,mtime,mode,user,grp,link,hardlink,implicit)
		SELECT p.id, ?2, json_extract(j.value,'$[4]'), json_extract(j.value,'$[5]'), json_extract(j.value,'$[6]'),
		       json_extract(j.value,'$[7]'), json_extract(j.value,'$[8]'), json_extract(j.value,'$[9]'),
		       json_extract(j.value,'$[10]'), json_extract(j.value,'$[11]'), json_extract(j.value,'$[12]')
		FROM json_each(?1) j JOIN paths p ON p.path=json_extract(j.value,'$[0]') ORDER BY j.key`, string(doc), b.snapID); err != nil {
		return err
	}
	b.rows = b.rows[:0]
	return nil
}

// ensureDir records p and its ancestors as implicit directories when the
// archive has not (yet) recorded them.
func (b *builder) ensureDir(ctx context.Context, p string) error {
	if b.dirs[p] {
		return nil
	}
	if p != "" {
		if err := b.ensureDir(ctx, parentOf(p)); err != nil {
			return err
		}
	}
	b.dirs[p] = true
	name := path.Base(p)
	if p == "" {
		name = ""
	}
	return b.stage(ctx, core.Node{Path: p, Name: name, Kind: core.KindDir, Implicit: true})
}

func (b *builder) add(ctx context.Context, e adapter.Entry) error {
	n := core.Node{Path: e.Path, Kind: kindOf(e.Type), Size: e.Size, MTime: e.MTime, Mode: e.Mode,
		User: e.User, Group: e.Group, LinkTarget: e.LinkTarget, HardlinkOf: e.HardlinkOf}
	if e.Path != "" {
		n.Name = path.Base(e.Path)
		if err := b.ensureDir(ctx, parentOf(e.Path)); err != nil {
			return err
		}
	}
	if n.Kind == core.KindDir {
		b.dirs[e.Path] = true // an explicit record supersedes an implicit one staged earlier
	}
	b.entries++
	return b.stage(ctx, n)
}

// IndexSnapshot indexes snap from src in a single transaction: either the
// snapshot becomes complete with every version row, or nothing of it exists
// (interruption, cancellation or error roll everything back). Re-indexing a
// name replaces the previous rows, which is how a rewritten snapshot is
// refreshed. It returns the number of entries indexed.
func (s *Store) IndexSnapshot(ctx context.Context, src Source, snap core.Snapshot) (int64, error) {
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("index %q: %w", snap.Name, busy(err))
	}
	defer func() { _ = tx.Rollback() }()

	// Another indexer may have finished this exact snapshot while we waited
	// for the write lock.
	var cur string
	switch err := tx.QueryRowContext(ctx, `SELECT archive_id FROM snapshots WHERE name=? AND status=?`, snap.Name, statusComplete).Scan(&cur); {
	case err == nil && cur == snap.ID:
		return 0, nil
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return 0, err
	}
	if err := removeSnapshot(ctx, tx, snap.Name); err != nil {
		return 0, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO snapshots(name, archive_id, time, status, indexed_at) VALUES(?,?,?,?,?)`,
		snap.Name, snap.ID, snap.Time.Unix(), statusIndexing, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	sid, _ := res.LastInsertId()
	b := &builder{tx: tx, snapID: sid, dirs: map[string]bool{}}
	if err := b.ensureDir(ctx, ""); err != nil {
		return 0, err
	}
	if err := src.WalkEntries(ctx, snap.Name, "", func(e adapter.Entry) error { return b.add(ctx, e) }); err != nil {
		return 0, fmt.Errorf("index %q: %w", snap.Name, err)
	}
	if err := b.flush(ctx); err != nil {
		return 0, fmt.Errorf("index %q: %w", snap.Name, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE snapshots SET status=? WHERE id=?`, statusComplete, sid); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("index %q: %w", snap.Name, err)
	}
	s.log.Debug("indexed snapshot", "snapshot", snap.Name, "entries", b.entries)
	return b.entries, nil
}

// removeSnapshot deletes a snapshot's rows and the paths no snapshot uses.
func removeSnapshot(ctx context.Context, tx *sql.Tx, name string) error {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM snapshots WHERE name=?`, name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM versions WHERE snap_id=?`, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM snapshots WHERE id=?`, id); err != nil {
		return err
	}
	// Only a snapshot that existed can have orphaned paths: the first index of
	// each snapshot skips this full sweep.
	_, err = tx.ExecContext(ctx, `DELETE FROM paths WHERE NOT EXISTS (SELECT 1 FROM versions v WHERE v.path_id=paths.id)`)
	return err
}

// Drift is the difference between the repository and the index (plan 5.4).
type Drift struct {
	Unindexed   []core.Snapshot // in the repository, not (completely) in the index
	Vanished    []string        // indexed, no longer in the repository
	Rewritten   []string        // same name, different archive id (a purge rewrote it)
	TotalInRepo int
}

// Clean reports whether index and repository agree.
func (d Drift) Clean() bool {
	return len(d.Unindexed) == 0 && len(d.Vanished) == 0 && len(d.Rewritten) == 0
}

// Drift compares the repository snapshots with the index without changing it.
func (s *Store) Drift(ctx context.Context, repo []core.Snapshot) (Drift, error) {
	idx, err := s.Indexed(ctx)
	if err != nil {
		return Drift{}, err
	}
	byName := map[string]IndexedSnapshot{}
	for _, is := range idx {
		byName[is.Name] = is
	}
	d := Drift{TotalInRepo: len(repo)}
	inRepo := map[string]bool{}
	for _, sn := range repo {
		inRepo[sn.Name] = true
		is, ok := byName[sn.Name]
		switch {
		case !ok:
			d.Unindexed = append(d.Unindexed, sn)
		case is.ArchiveID != sn.ID:
			d.Rewritten = append(d.Rewritten, sn.Name)
			d.Unindexed = append(d.Unindexed, sn)
		}
	}
	for _, is := range idx {
		if !inRepo[is.Name] {
			d.Vanished = append(d.Vanished, is.Name)
		}
	}
	return d, nil
}

// Sync reconciles the index with the repository's snapshot list: versions of
// vanished snapshots are removed, rewritten snapshots are invalidated (so
// they read as unindexed until reindexed). It returns the drift it found
// before correcting it.
func (s *Store) Sync(ctx context.Context, repo []core.Snapshot) (Drift, error) {
	d, err := s.Drift(ctx, repo)
	if err != nil || (len(d.Vanished) == 0 && len(d.Rewritten) == 0) {
		return d, err
	}
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		return d, busy(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, n := range append(append([]string{}, d.Vanished...), d.Rewritten...) {
		if err := removeSnapshot(ctx, tx, n); err != nil {
			return d, err
		}
	}
	if err := tx.Commit(); err != nil {
		return d, err
	}
	s.log.Info("index synced", "vanished", len(d.Vanished), "rewritten", len(d.Rewritten))
	return d, nil
}

// IndexMissing indexes every snapshot of repo that the index does not hold
// completely, newest first so recent data becomes searchable first. progress
// (optional) is called before each snapshot with its position.
func (s *Store) IndexMissing(ctx context.Context, src Source, repo []core.Snapshot, progress func(sn core.Snapshot, i, n int)) error {
	d, err := s.Sync(ctx, repo)
	if err != nil {
		return err
	}
	for i, sn := range d.Unindexed {
		if progress != nil {
			progress(sn, i+1, len(d.Unindexed))
		}
		if _, err := s.IndexSnapshot(ctx, src, sn); err != nil {
			return err
		}
	}
	return nil
}
