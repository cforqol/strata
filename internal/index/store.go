// SPDX-License-Identifier: AGPL-3.0-or-later

// Package index is the disposable SQLite index (plan 5). It accelerates the
// core but never replaces it: everything in it can be rebuilt from the
// repository, and the core answers from the repository whenever the index
// cannot (docs/adr/0013-index.md).
package index

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver: keeps the binary static
)

// schemaVersion changes whenever the table layout does; a mismatch rebuilds.
const schemaVersion = "1"

// Snapshot status values. A snapshot row becomes complete in the same
// transaction as its last version row, so a partial snapshot never is.
const (
	statusIndexing = "indexing"
	statusComplete = "complete"
)

const schema = `
CREATE TABLE meta (k TEXT PRIMARY KEY, v TEXT NOT NULL) WITHOUT ROWID;
CREATE TABLE snapshots (
	id         INTEGER PRIMARY KEY,
	name       TEXT NOT NULL UNIQUE,
	archive_id TEXT NOT NULL,
	time       INTEGER NOT NULL,
	status     TEXT NOT NULL,
	indexed_at INTEGER NOT NULL
);
CREATE TABLE paths (
	id       INTEGER PRIMARY KEY,
	path     TEXT NOT NULL UNIQUE,
	parent   TEXT NOT NULL,
	basename TEXT NOT NULL,
	kind     TEXT NOT NULL,
	depth    INTEGER NOT NULL
);
CREATE INDEX paths_parent ON paths(parent);
CREATE INDEX paths_basename ON paths(basename);
CREATE TABLE versions (
	path_id     INTEGER NOT NULL,
	snap_id     INTEGER NOT NULL,
	kind        TEXT NOT NULL,
	size        INTEGER NOT NULL,
	mtime       INTEGER NOT NULL,
	mode        TEXT NOT NULL,
	user        TEXT NOT NULL,
	grp         TEXT NOT NULL,
	link        TEXT NOT NULL,
	hardlink    TEXT NOT NULL,
	implicit    INTEGER NOT NULL,
	PRIMARY KEY (path_id, snap_id)
) WITHOUT ROWID;
CREATE INDEX versions_snap ON versions(snap_id);
`

// Store is the SQLite index. It is safe for concurrent use.
type Store struct {
	db   *sql.DB // readers: deferred transactions, never take the write lock
	wdb  *sql.DB // writers: every transaction starts as BEGIN IMMEDIATE, so indexers queue
	path string
	log  *slog.Logger
}

// Open opens (creating if needed) the index file at path. A file that is not
// a usable index of the current schema is discarded and recreated: the index
// is disposable by design.
func Open(path string, log *slog.Logger) (*Store, error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	s := &Store{path: path, log: log.With("component", "index")}
	if err := precreate(path); err != nil {
		return nil, fmt.Errorf("index: %w", err)
	}
	if err := s.connect(); err != nil {
		// A damaged index is disposable, but only a file that is ours to
		// discard (empty or SQLite) is ever deleted, and never because the
		// database was merely busy.
		if !isMissingSchema(err) || !discardable(path) {
			return nil, fmt.Errorf("index: %s is not a usable index and is not removed automatically: %w", path, err)
		}
		s.log.Info("index file unreadable; recreating", "err", err)
		for _, suffix := range []string{"", "-wal", "-shm"} {
			_ = os.Remove(path + suffix)
		}
		if err := precreate(path); err != nil {
			return nil, fmt.Errorf("index: %w", err)
		}
		if err := s.connect(); err != nil {
			return nil, err
		}
	}
	restrict(path)
	ok, err := s.schemaOK()
	if err != nil && !isMissingSchema(err) {
		// Busy or otherwise transient: never wipe a healthy index because of it.
		_ = s.Close()
		return nil, fmt.Errorf("index: %w", err)
	}
	if err != nil || !ok {
		if s.foreignTables() {
			_ = s.Close()
			return nil, fmt.Errorf("index: %s is a database that is not a strata index; refusing to modify it (check [index] path)", path)
		}
		s.log.Info("index unusable or outdated; rebuilding", "err", err)
		if err := s.reset(context.Background(), "", true); err != nil {
			_ = s.Close()
			return nil, err
		}
	}
	return s, nil
}

// busyTimeoutMS is how long a connection waits for a lock held by another process.
var busyTimeoutMS = 10000

// ErrBusy means another process holds the index's write lock (typically a
// background indexer working through a large snapshot).
var ErrBusy = errors.New("index is busy")

// busy wraps err in ErrBusy when SQLite reported a lock timeout.
func busy(err error) error {
	if err == nil {
		return nil
	}
	m := err.Error()
	if strings.Contains(m, "SQLITE_BUSY") || strings.Contains(m, "database is locked") {
		return fmt.Errorf("%w: %w", ErrBusy, err)
	}
	return err
}

// isMissingSchema recognizes "this file has no index of ours in it".
func isMissingSchema(err error) bool {
	if errors.Is(err, sql.ErrNoRows) {
		return true
	}
	m := err.Error()
	return strings.Contains(m, "no such table") || strings.Contains(m, "not a database") || strings.Contains(m, "malformed")
}

// precreate makes the database file with mode 0600 so it is never readable by
// others, whatever the umask: it lists every backed-up path name.
func precreate(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600) // #nosec G304 -- the configured index path
	if err != nil {
		return err
	}
	return f.Close()
}

// foreignTables reports whether the database holds tables that are not ours:
// any table when strata's meta table is missing, or any table of another name.
// Such a file is someone else's data and must never be dropped or extended.
func (s *Store) foreignTables() bool {
	rows, err := s.db.QueryContext(context.Background(), `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		return false
	}
	defer func() { _ = rows.Close() }()
	ours := map[string]bool{"versions": true, "paths": true, "snapshots": true, "meta": true}
	n, hasMeta, extra := 0, false, false
	for rows.Next() {
		var name string
		if rows.Scan(&name) != nil {
			return false
		}
		n++
		hasMeta = hasMeta || name == "meta"
		extra = extra || !ours[name]
	}
	return n > 0 && (!hasMeta || extra)
}

// restrict closes the database, journal and shared-memory files to everyone but the owner.
func restrict(path string) {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if st, err := os.Lstat(path + suffix); err != nil || st.Mode()&os.ModeSymlink != 0 {
			continue // never chmod through a link
		}
		if err := os.Chmod(path+suffix, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Default().Debug("index: cannot restrict file", "file", path+suffix, "err", err)
		}
	}
}

// discardable reports whether the file at path is empty or starts with the
// SQLite magic, i.e. is something strata may delete and recreate.
func discardable(path string) bool {
	f, err := os.Open(path) // #nosec G304 -- the configured index path
	if err != nil {
		return true
	}
	defer func() { _ = f.Close() }()
	head := make([]byte, len(sqliteMagic))
	n, _ := io.ReadFull(f, head)
	return n == 0 || string(head[:n]) == sqliteMagic
}

const sqliteMagic = "SQLite format 3\x00"

func (s *Store) dsn(immediate bool) string {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout("+strconv.Itoa(busyTimeoutMS)+")")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "secure_delete(ON)") // freed pages (purged path names) are zeroed
	if immediate {
		// Writers queue for the write lock when they begin instead of failing late.
		q.Set("_txlock", "immediate")
	}
	u := url.URL{Scheme: "file", Opaque: (&url.URL{Path: s.path}).EscapedPath(), RawQuery: q.Encode()}
	return u.String()
}

func (s *Store) connect() error {
	var dbs [2]*sql.DB
	for i := range dbs {
		db, err := sql.Open("sqlite", s.dsn(i == 1))
		if err == nil {
			err = db.PingContext(context.Background())
		}
		if err != nil {
			if db != nil {
				_ = db.Close()
			}
			if i == 1 {
				_ = dbs[0].Close()
			}
			return fmt.Errorf("index: %w", err)
		}
		dbs[i] = db
	}
	s.db, s.wdb = dbs[0], dbs[1]
	return nil
}

// Close releases the database.
func (s *Store) Close() error { return errors.Join(s.db.Close(), s.wdb.Close()) }

func (s *Store) schemaOK() (bool, error) {
	var v string
	err := s.db.QueryRowContext(context.Background(), `SELECT v FROM meta WHERE k='schema'`).Scan(&v)
	if err != nil {
		return false, err
	}
	if v != schemaVersion {
		return false, nil
	}
	// Anything not complete is a leftover of a crash: drop it now.
	return true, s.dropIncomplete()
}

// reset discards every table and recreates the schema in one transaction (DDL
// is transactional in SQLite), so a crash never leaves half a schema. A
// non-empty fingerprint is stored again.
func (s *Store) reset(ctx context.Context, fingerprint string, onlyIfUnusable bool) error {
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("index reset: %w", busy(err))
	}
	defer func() { _ = tx.Rollback() }()
	if onlyIfUnusable {
		// Another process may have created the schema while we waited for the
		// write lock; never wipe what it just built.
		var v string
		if tx.QueryRowContext(ctx, `SELECT v FROM meta WHERE k='schema'`).Scan(&v) == nil && v == schemaVersion {
			return nil
		}
	}
	for _, t := range []string{"versions", "paths", "snapshots", "meta"} {
		if _, err := tx.ExecContext(ctx, `DROP TABLE IF EXISTS `+t); err != nil {
			return fmt.Errorf("index reset: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("index reset: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta(k,v) VALUES('schema',?)`, schemaVersion); err != nil {
		return err
	}
	if fingerprint != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO meta(k,v) VALUES('fingerprint',?)`, fingerprint); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) dropIncomplete() error {
	// Committed non-complete rows cannot arise from this code (a snapshot is
	// one transaction); look first so a reader never waits for the write lock.
	var anyRow int
	err := s.db.QueryRowContext(context.Background(), `SELECT EXISTS(SELECT 1 FROM snapshots WHERE status<>?)`, statusComplete).Scan(&anyRow)
	if err != nil || anyRow == 0 {
		return err
	}
	tx, err := s.wdb.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(context.Background(), `DELETE FROM versions WHERE snap_id IN (SELECT id FROM snapshots WHERE status<>?)`, statusComplete); err != nil {
		return err
	}
	if _, err := tx.ExecContext(context.Background(), `DELETE FROM snapshots WHERE status<>?`, statusComplete); err != nil {
		return err
	}
	return tx.Commit()
}

// Bind ties the index to a repository. A different fingerprint than the one
// stored forces a rebuild (plan 5.3); rebuilt reports whether that happened.
// Concurrent first binds are safe: the first writer wins and the others read
// its value.
func (s *Store) Bind(ctx context.Context, fingerprint string) (rebuilt bool, err error) {
	if fingerprint == "" {
		return false, errors.New("index: empty repository fingerprint")
	}
	var cur string
	err = s.db.QueryRowContext(ctx, `SELECT v FROM meta WHERE k='fingerprint'`).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err = s.wdb.ExecContext(ctx, `INSERT OR IGNORE INTO meta(k,v) VALUES('fingerprint',?)`, fingerprint); err != nil {
			return false, err
		}
		err = s.db.QueryRowContext(ctx, `SELECT v FROM meta WHERE k='fingerprint'`).Scan(&cur)
	}
	switch {
	case err != nil:
		return false, err
	case cur == fingerprint:
		return false, nil
	}
	s.log.Warn("index belongs to another repository; rebuilding")
	if err := s.reset(ctx, fingerprint, false); err != nil {
		return false, err
	}
	return true, nil
}

// Rebuild discards all indexed data, keeping the binding.
func (s *Store) Rebuild(ctx context.Context) error {
	var fp string
	err := s.db.QueryRowContext(ctx, `SELECT v FROM meta WHERE k='fingerprint'`).Scan(&fp)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return s.reset(ctx, fp, false)
}

// IndexedSnapshot is a snapshot row of the index.
type IndexedSnapshot struct {
	Name      string
	ArchiveID string
	Time      time.Time
	IndexedAt time.Time
}

// Indexed lists the complete snapshots.
func (s *Store) Indexed(ctx context.Context) ([]IndexedSnapshot, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name, archive_id, time, indexed_at FROM snapshots WHERE status=? ORDER BY time DESC, name DESC`, statusComplete)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []IndexedSnapshot
	for rows.Next() {
		var is IndexedSnapshot
		var t, at int64
		if err := rows.Scan(&is.Name, &is.ArchiveID, &t, &at); err != nil {
			return nil, err
		}
		is.Time, is.IndexedAt = time.Unix(t, 0).UTC(), time.Unix(at, 0).UTC()
		out = append(out, is)
	}
	return out, rows.Err()
}

// Complete reports whether the named snapshot is fully indexed.
func (s *Store) Complete(ctx context.Context, name string) bool {
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM snapshots WHERE name=? AND status=?`, name, statusComplete).Scan(&one)
	return err == nil
}

// Discard closes the store and deletes its files. The index is disposable and
// rebuilds itself on next use.
func (s *Store) Discard() error {
	err := s.Close()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if rerr := os.Remove(s.path + suffix); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			err = errors.Join(err, rerr)
		}
	}
	return err
}

// Scrub rewrites the database file so that rows deleted earlier (a purged
// secret's path names) no longer sit in free pages or the write-ahead log.
func (s *Store) Scrub(ctx context.Context) error {
	for _, q := range []string{`PRAGMA wal_checkpoint(TRUNCATE)`, `VACUUM`, `PRAGMA wal_checkpoint(TRUNCATE)`} {
		if _, err := s.wdb.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("index scrub: %w", busy(err))
		}
	}
	return nil
}
