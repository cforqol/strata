// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cforqol/strata/internal/adapter"
)

// ForgetRequest deletes exactly one snapshot (plan 9.2). Unlike retention it
// is explicit, so it asks the user to restate the snapshot's name.
type ForgetRequest struct {
	Snapshot string
	Confirm  string
	// AllowNoSafety lets the deletion run without a storage snapshot.
	AllowNoSafety bool
	Grace         time.Duration
}

// Forget removes one snapshot behind the same safety net as a purge: a
// storage snapshot first, rolled back when the deletion or the check fails.
func Forget(ctx context.Context, d PurgeDeps, req ForgetRequest) (res PurgeResult, err error) {
	now := d.Now
	if now == nil {
		now = time.Now
	}
	switch {
	case req.Snapshot == "" || strings.ContainsAny(req.Snapshot, "\x00/\n"):
		return res, errors.New("invalid snapshot name")
	case d.AppendOnly:
		return res, ErrAppendOnly
	case req.Confirm != req.Snapshot:
		return res, ErrConfirm
	case d.Store == nil && !req.AllowNoSafety:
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
	repoID, err := d.Repo.RepositoryID(ctx)
	if err != nil {
		return res, fmt.Errorf("cannot read the repository, nothing was changed: %w", err)
	}
	res.Affected = []string{req.Snapshot}
	if d.Store != nil {
		name := SafetyPrefix + now().UTC().Format("20060102T150405Z")
		if err := d.Store.Snapshot(ctx, name); err != nil {
			step(1, "storage snapshot", "failed", Excerpt(err.Error()))
			return res, fmt.Errorf("could not create the safety snapshot, nothing was changed: %w", err)
		}
		res.Safety = name
		step(1, "storage snapshot", "ok", name)
	} else {
		step(1, "storage snapshot", "skipped", "no dataset configured; this cannot be undone")
	}
	touched := false
	fail := func(n int, name string, cause error) (PurgeResult, error) {
		step(n, name, "failed", Excerpt(cause.Error()))
		return res, d.recover(ctx, &res, touched, repoID, cause)
	}
	touched = true
	if err := d.Repo.DeleteArchive(ctx, req.Snapshot); err != nil {
		if errors.Is(err, adapter.KindLock) || errors.Is(err, adapter.KindUnreachable) || errors.Is(err, adapter.KindAuth) {
			touched = false // borg never started deleting
		}
		return fail(2, "delete snapshot", err)
	}
	step(2, "delete snapshot", "ok", req.Snapshot)
	if err := d.Repo.Compact(ctx); err != nil {
		return fail(3, "reclaim space", err)
	}
	step(3, "reclaim space", "ok", "")
	if err := d.Repo.CheckRepository(ctx); err != nil {
		return fail(4, "verify integrity", err)
	}
	step(4, "verify integrity", "ok", "")
	if d.Reindex != nil {
		if err := d.Reindex(ctx); err != nil {
			step(5, "refresh index", "warning", Excerpt(err.Error())+"; it rebuilds itself on next use")
		} else {
			step(5, "refresh index", "ok", "")
		}
	}
	if d.Store != nil {
		res.Expired = d.expire(ctx, req.Grace, now(), res.Safety)
		step(6, "retain safety snapshot", "ok", fmt.Sprintf("%s kept for %s; %d expired removed", res.Safety, req.Grace, len(res.Expired)))
	}
	return res, nil
}
