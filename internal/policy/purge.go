// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/cforqol/strata/internal/adapter"
)

// Purge failures a caller maps to a message.
var (
	ErrAppendOnly     = errors.New("purge is unavailable: the repository is configured append-only (plan 9.4)")
	ErrMounted        = errors.New("refusing to purge while the repository is mounted")
	ErrConfirm        = errors.New("the confirmation does not match the path")
	ErrNoSafetyNet    = errors.New("no storage dataset is configured, so there is no safety snapshot to fall back on")
	ErrNoSpace        = errors.New("not enough free space for a full rewrite")
	ErrNothingToPurge = errors.New("the path is in none of the snapshots")
	ErrBusy           = errors.New("another strata run holds the local lock; try again when it has finished")
)

// PurgeRepo is what a purge needs from the engine.
type PurgeRepo interface {
	WalkEntries(ctx context.Context, archive, prefix string, fn func(adapter.Entry) error) error
	Recreate(ctx context.Context, archive string, excludePaths []string) error
	DeleteArchive(ctx context.Context, name string) error
	// DropLocalCache forgets the client-side cache after a storage rollback.
	DropLocalCache(ctx context.Context, repoID string) error
	// RepositoryID is the stable repository id, needed to reset that cache.
	RepositoryID(ctx context.Context) (string, error)
	Compact(ctx context.Context) error
	CheckRepository(ctx context.Context) error
}

// PurgeRequest is one purge of a path from every snapshot (plan 9.3).
type PurgeRequest struct {
	// Path is the snapshot-relative path to remove from all history.
	Path string
	// Confirm is what the user typed to confirm; it must restate Path.
	Confirm string
	// DryRun only identifies the affected snapshots.
	DryRun bool
	// AllowNoSafety lets a purge run without a storage snapshot. Never the default.
	AllowNoSafety bool
	// Grace is how long safety snapshots are kept (plan 10.2).
	Grace time.Duration
}

// PurgeDeps are the collaborators, all injectable.
type PurgeDeps struct {
	Repo       PurgeRepo
	Store      Storage // nil when no dataset is configured
	AppendOnly bool
	// Mounted returns a non-empty reason while the repository is mounted.
	Mounted func() string
	// Archives lists the snapshots that may hold the path: the index's
	// answer, widened to unindexed snapshots by the caller. Every one is
	// verified against the repository.
	Archives func(ctx context.Context, path string) ([]string, error)
	// LocalSpace measures free space and the size of the repository when it
	// is a plain local directory and no Store is configured.
	LocalSpace func() (free, need int64, err error)
	// Reindex drops what the index knows about rewritten snapshots.
	Reindex func(ctx context.Context) error
	Now     func() time.Time
	// Lock takes the local run lock without waiting: a backup that wrote
	// between the safety snapshot and a rollback would be lost. ok=false
	// means a run is active. nil skips locking (tests).
	Lock func() (unlock func(), ok bool, err error)
	// Progress receives each step as it completes.
	Progress func(PurgeStep)
}

// PurgeStep reports one of the ordered steps.
type PurgeStep struct {
	N      int    `json:"step"`
	Name   string `json:"name"`
	Status string `json:"status"` // ok, skipped, failed, warning
	Detail string `json:"detail"`
}

// PurgeResult is the outcome of a purge.
type PurgeResult struct {
	Steps      []PurgeStep
	Affected   []string
	Safety     string // name of the safety snapshot, kept for the grace period
	RolledBack bool
	Expired    []string
}

// CleanPurgePath normalizes a user path to the snapshot-relative form and
// rejects what must never be a purge target (everything, or nothing).
func CleanPurgePath(p string) (string, error) {
	if strings.ContainsAny(p, "\x00\n") {
		return "", errors.New("the path contains a NUL or newline")
	}
	var parts []string
	for _, s := range strings.Split(p, "/") {
		switch s {
		case "", ".":
		case "..":
			return "", errors.New("the path must not contain a parent reference (dot-dot)")
		default:
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		return "", errors.New("refusing to purge the whole snapshot tree; name a file or folder")
	}
	return strings.Join(parts, "/"), nil
}

// Purge runs the fixed procedure of plan 9.3. Any failure after the data may
// have been touched restores the safety snapshot.
func Purge(ctx context.Context, d PurgeDeps, req PurgeRequest) (res PurgeResult, err error) {
	now := d.Now
	if now == nil {
		now = time.Now
	}
	path, err := CleanPurgePath(req.Path)
	if err != nil {
		return res, err
	}
	if d.AppendOnly {
		return res, ErrAppendOnly
	}
	if req.Confirm != path && req.Confirm != req.Path {
		return res, ErrConfirm
	}
	if d.Store == nil && !req.AllowNoSafety && !req.DryRun {
		return res, ErrNoSafetyNet
	}
	if d.Mounted != nil {
		if why := d.Mounted(); why != "" {
			return res, fmt.Errorf("%w (%s)", ErrMounted, why)
		}
	}
	unlock, err := d.acquire()
	if err != nil {
		return res, err
	}
	defer unlock()
	// A mount may have appeared while waiting for the lock.
	if d.Mounted != nil {
		if why := d.Mounted(); why != "" {
			return res, fmt.Errorf("%w (%s)", ErrMounted, why)
		}
	}
	step := func(n int, name, status, detail string) {
		s := PurgeStep{N: n, Name: name, Status: status, Detail: detail}
		res.Steps = append(res.Steps, s)
		if d.Progress != nil {
			d.Progress(s)
		}
	}

	repoID := ""
	if !req.DryRun {
		if repoID, err = d.Repo.RepositoryID(ctx); err != nil {
			return res, fmt.Errorf("cannot read the repository, nothing was changed: %w", err)
		}
	}

	// Step 1: the safety net.
	if !req.DryRun {
		if d.Store == nil {
			step(1, "storage snapshot", "skipped", "no dataset configured; proceeding without a safety net as requested")
		} else {
			name := SafetyPrefix + now().UTC().Format("20060102T150405Z")
			if err := d.Store.Snapshot(ctx, name); err != nil {
				step(1, "storage snapshot", "failed", Excerpt(err.Error()))
				return res, fmt.Errorf("could not create the safety snapshot, nothing was changed: %w", err)
			}
			res.Safety = name
			step(1, "storage snapshot", "ok", name)
		}
	}
	touched := false
	fail := func(n int, name string, cause error) (PurgeResult, error) {
		step(n, name, "failed", Excerpt(cause.Error()))
		return res, d.recover(ctx, &res, touched, repoID, cause)
	}

	// Step 2: space.
	if !req.DryRun {
		free, need, known, serr := d.space(ctx)
		switch {
		case serr != nil:
			return fail(2, "free space", serr)
		case !known:
			step(2, "free space", "skipped", "cannot be measured for a remote repository without a dataset")
		case free < need:
			return fail(2, "free space", fmt.Errorf("%w: %d bytes free, %d needed", ErrNoSpace, free, need))
		default:
			step(2, "free space", "ok", fmt.Sprintf("%d bytes free, %d needed", free, need))
		}
	}

	// Step 3: affected snapshots, candidates verified against the repository.
	cands, err := d.Archives(ctx, path)
	if err != nil {
		return fail(3, "identify snapshots", err)
	}
	for _, a := range uniqueSorted(cands) {
		found := false
		stop := errors.New("found")
		werr := d.Repo.WalkEntries(ctx, a, path, func(adapter.Entry) error { found = true; return stop })
		if werr != nil && !errors.Is(werr, stop) {
			return fail(3, "identify snapshots", werr)
		}
		if found {
			res.Affected = append(res.Affected, a)
		}
	}
	if len(res.Affected) == 0 {
		step(3, "identify snapshots", "ok", "none")
		d.dropUnused(ctx, &res)
		return res, ErrNothingToPurge
	}
	step(3, "identify snapshots", "ok", fmt.Sprintf("%d: %s", len(res.Affected), strings.Join(res.Affected, ", ")))
	if req.DryRun {
		return res, nil
	}

	// Step 4: rewrite.
	touched = true
	for i, a := range res.Affected {
		if err := d.Repo.Recreate(ctx, a, []string{path}); err != nil {
			return fail(4, "rewrite snapshots", fmt.Errorf("%s (%d of %d): %w", a, i+1, len(res.Affected), err))
		}
	}
	step(4, "rewrite snapshots", "ok", fmt.Sprintf("%d rewritten", len(res.Affected)))

	// Step 5: reclaim.
	if err := d.Repo.Compact(ctx); err != nil {
		return fail(5, "reclaim space", err)
	}
	step(5, "reclaim space", "ok", "")

	// Step 6: integrity, and proof that the path is gone.
	if err := d.Repo.CheckRepository(ctx); err != nil {
		return fail(6, "verify integrity", err)
	}
	for _, a := range res.Affected {
		still := false
		stop := errors.New("found")
		werr := d.Repo.WalkEntries(ctx, a, path, func(adapter.Entry) error { still = true; return stop })
		if werr != nil && !errors.Is(werr, stop) {
			return fail(6, "verify integrity", werr)
		}
		if still {
			return fail(6, "verify integrity", fmt.Errorf("%s still holds the path after the rewrite", a))
		}
	}
	step(6, "verify integrity", "ok", "repository consistent, path absent from every rewritten snapshot")

	// Step 7: the index forgets the rewritten snapshots. It is disposable, so
	// a failure here never undoes the purge.
	if d.Reindex != nil {
		if err := d.Reindex(ctx); err != nil {
			step(7, "refresh index", "warning", Excerpt(err.Error())+"; it rebuilds itself on next use")
		} else {
			step(7, "refresh index", "ok", "rewritten snapshots will be re-indexed")
		}
	} else {
		step(7, "refresh index", "skipped", "index disabled")
	}

	// Step 8: keep the safety snapshot for the grace period; drop expired ones.
	if d.Store != nil {
		res.Expired = d.expire(ctx, req.Grace, now(), res.Safety)
		step(8, "retain safety snapshot", "ok", fmt.Sprintf("%s kept for %s; %d expired removed", res.Safety, req.Grace, len(res.Expired)))
	} else {
		step(8, "retain safety snapshot", "skipped", "no safety snapshot was taken")
	}
	return res, nil
}

// acquire takes the local run lock, or reports that a run is active.
func (d PurgeDeps) acquire() (func(), error) {
	if d.Lock == nil {
		return func() {}, nil
	}
	unlock, ok, err := d.Lock()
	switch {
	case err != nil:
		return nil, fmt.Errorf("cannot take the local run lock: %w", err)
	case !ok:
		return nil, ErrBusy
	}
	return unlock, nil
}

func (d PurgeDeps) space(ctx context.Context) (free, need int64, known bool, err error) {
	if d.Store != nil {
		a, u, err := d.Store.Space(ctx)
		return a, u, err == nil, err
	}
	if d.LocalSpace != nil {
		f, n, err := d.LocalSpace()
		return f, n, err == nil, err
	}
	return 0, 0, false, nil
}

// recover restores the safety snapshot when data may have changed, and
// returns the error to report. The rollback survives cancellation: an
// interrupt must still leave a usable repository.
func (d PurgeDeps) recover(ctx context.Context, res *PurgeResult, touched bool, repoID string, cause error) error {
	if res.Safety == "" || d.Store == nil {
		if touched {
			return fmt.Errorf("purge failed and there is no safety snapshot to restore; run `strata verify --structure` and inspect the repository: %w", cause)
		}
		return cause
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	if !touched {
		if err := d.Store.Destroy(rctx, res.Safety); err == nil {
			res.Safety = ""
		}
		return fmt.Errorf("nothing was changed: %w", cause)
	}
	if err := d.Store.Rollback(rctx, res.Safety); err != nil {
		return fmt.Errorf("purge failed AND the rollback failed (%s); restore the dataset to snapshot %q by hand before using the repository: %w",
			Excerpt(err.Error()), res.Safety, cause)
	}
	res.RolledBack = true
	if err := d.Repo.DropLocalCache(rctx, repoID); err != nil {
		return fmt.Errorf("the repository was restored, but this machine's cache of it could not be reset (%s); run `borg delete --cache-only` on the repository: %w", Excerpt(err.Error()), cause)
	}
	return fmt.Errorf("the repository was restored to its state before the purge: %w", cause)
}

// dropUnused removes a safety snapshot that protected nothing.
func (d PurgeDeps) dropUnused(ctx context.Context, res *PurgeResult) {
	if d.Store != nil && res.Safety != "" {
		if err := d.Store.Destroy(ctx, res.Safety); err == nil {
			res.Safety = ""
		}
	}
}

// expire removes safety snapshots older than grace, never the keep one.
func (d PurgeDeps) expire(ctx context.Context, grace time.Duration, now time.Time, keep string) []string {
	names, err := d.Store.List(ctx)
	if err != nil {
		return nil
	}
	var gone []string
	for _, n := range names {
		if n == keep || !strings.HasPrefix(n, SafetyPrefix) {
			continue
		}
		t, err := time.Parse("20060102T150405Z", strings.TrimPrefix(n, SafetyPrefix))
		if err != nil || now.Sub(t) <= grace {
			continue
		}
		if d.Store.Destroy(ctx, n) == nil {
			gone = append(gone, n)
		}
	}
	return gone
}

func uniqueSorted(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}
