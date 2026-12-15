// SPDX-License-Identifier: AGPL-3.0-or-later

package index

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/cforqol/strata/internal/core"
)

// syncWait bounds how long reading the snapshot list waits to reconcile the index.
const syncWait = 2 * time.Second

// Fallback is the direct core the indexed one falls through to (plan 4.3).
type Fallback interface {
	core.FS
	Repository(ctx context.Context) (core.Repository, error)
}

// FS serves from the index when a snapshot is fully indexed and from the
// repository otherwise, so indexing is never a prerequisite (plan 5.5). A
// fall-through records the snapshot as pending; whoever owns the process
// (the CLI) decides how to index it in the background.
type FS struct {
	store *Store
	next  Fallback
	log   *slog.Logger

	bindOnce sync.Once
	bindErr  error

	mu      sync.Mutex
	pending map[string]core.Snapshot
	known   map[string]core.Snapshot // latest snapshot list, by name
}

var _ core.FS = (*FS)(nil)

// NewFS returns the indexed core over store, falling through to next. log may be nil.
func NewFS(store *Store, next Fallback, log *slog.Logger) *FS {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &FS{store: store, next: next, log: log.With("component", "indexfs"),
		pending: map[string]core.Snapshot{}, known: map[string]core.Snapshot{}}
}

// Store exposes the underlying index (for diagnostics and search).
func (f *FS) Store() *Store { return f.store }

// bind ties the index to the repository once per process.
func (f *FS) bind(ctx context.Context) error {
	f.bindOnce.Do(func() {
		repo, err := f.next.Repository(ctx)
		if err != nil {
			f.bindErr = err
			return
		}
		_, f.bindErr = f.store.Bind(ctx, repo.ID)
	})
	return f.bindErr
}

// Ready binds the index to the repository (once); an error means the index is
// unusable and callers answer from the repository.
func (f *FS) Ready(ctx context.Context) error { return f.bind(ctx) }

// Snapshots lists snapshots from the repository (cheap) and reconciles the
// index with them: versions of vanished snapshots disappear and rewritten
// snapshots are invalidated (plan 5.3).
func (f *FS) Snapshots(ctx context.Context) ([]core.Snapshot, error) {
	snaps, err := f.next.Snapshots(ctx)
	if err != nil {
		return nil, err
	}
	if err := f.bind(ctx); err != nil {
		f.log.Warn("index unavailable; answering from the repository", "err", err)
		return snaps, nil
	}
	// A background indexer may hold the write lock for minutes: do not make
	// the user's command wait for housekeeping; it happens on a later run.
	// The driver ignores contexts while waiting for a lock, so the wait is
	// bounded here; an abandoned sync finishes (or fails) on its own.
	done := make(chan error, 1)
	go func() {
		_, err := f.store.Sync(context.WithoutCancel(ctx), snaps)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			f.log.Warn("index sync failed", "err", err)
		}
	case <-time.After(syncWait):
		f.log.Debug("index busy; sync left for a later run")
	case <-ctx.Done():
	}
	f.mu.Lock()
	f.known = map[string]core.Snapshot{}
	for _, s := range snaps {
		f.known[s.Name] = s
	}
	f.mu.Unlock()
	return snaps, nil
}

// served reports whether the index can answer for snapshot; otherwise the
// snapshot is queued for indexing.
func (f *FS) served(ctx context.Context, snapshot string) bool {
	if f.bind(ctx) == nil && f.store.Complete(ctx, snapshot) {
		return true
	}
	f.mu.Lock()
	if sn, ok := f.known[snapshot]; ok {
		f.pending[snapshot] = sn
	}
	f.mu.Unlock()
	return false
}

// Pending lists snapshots that a fall-through found unindexed.
func (f *FS) Pending() []core.Snapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]core.Snapshot, 0, len(f.pending))
	for _, s := range f.pending {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].NewerThan(out[j]) })
	return out
}

// Resolve implements core.FS.
func (f *FS) Resolve(ctx context.Context, snapshot, path string) (core.Node, error) {
	if f.served(ctx, snapshot) {
		if n, err := f.store.Resolve(ctx, snapshot, path); err == nil || isDomain(err) {
			return n, err
		}
	}
	return f.next.Resolve(ctx, snapshot, path)
}

// Children implements core.FS.
func (f *FS) Children(ctx context.Context, snapshot, path string) ([]core.Node, error) {
	if f.served(ctx, snapshot) {
		if n, err := f.store.Children(ctx, snapshot, path); err == nil || isDomain(err) {
			return n, err
		}
	}
	return f.next.Children(ctx, snapshot, path)
}

// Subtree implements core.FS.
func (f *FS) Subtree(ctx context.Context, snapshot, path string, maxDepth int) ([]core.Node, error) {
	if f.served(ctx, snapshot) {
		if n, err := f.store.Subtree(ctx, snapshot, path, maxDepth); err == nil || isDomain(err) {
			return n, err
		}
	}
	return f.next.Subtree(ctx, snapshot, path, maxDepth)
}

// Open streams from the repository: content is never indexed.
func (f *FS) Open(ctx context.Context, snapshot, path string) (io.ReadCloser, error) {
	if f.served(ctx, snapshot) {
		n, err := f.store.Resolve(ctx, snapshot, path)
		if err == nil {
			if n.Kind != core.KindFile {
				return nil, &core.PathError{Snapshot: snapshot, Path: n.Path, Err: core.ErrNotFile}
			}
			return f.next.Open(ctx, snapshot, path)
		}
		if isDomain(err) {
			return nil, err
		}
	}
	return f.next.Open(ctx, snapshot, path)
}

// Versions answers from the index when every examined snapshot is indexed and
// from the repository otherwise.
func (f *FS) Versions(ctx context.Context, path string, limit int) (core.VersionList, error) {
	snaps, err := f.Snapshots(ctx)
	if err != nil {
		return core.VersionList{}, err
	}
	res := core.VersionList{Total: len(snaps)}
	if limit > 0 && len(snaps) > limit {
		snaps = snaps[:limit]
	}
	res.Searched = len(snaps)
	all := true
	for _, sn := range snaps {
		if !f.served(ctx, sn.Name) {
			all = false
		}
	}
	if all {
		vs, err := f.store.Versions(ctx, path, snaps)
		if err == nil {
			res.Versions = vs
			return res, nil
		}
		if isDomain(err) {
			return core.VersionList{}, err
		}
		f.log.Warn("index query failed; answering from the repository", "err", err)
	}
	return f.next.Versions(ctx, path, limit)
}

// isDomain reports errors that are answers (not found, not a directory...)
// rather than index failures.
func isDomain(err error) bool {
	var pe *core.PathError
	return errors.As(err, &pe) || errors.Is(err, core.ErrTooLarge)
}
