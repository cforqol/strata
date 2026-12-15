// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/cforqol/strata/internal/adapter"
)

// Exit codes of a run (plan 18.1); they match the frontend's.
const (
	ExitOK          = 0
	ExitPartial     = 1
	ExitUnreachable = 2
	ExitRepo        = 3
	ExitConfig      = 4
)

// Capacity thresholds (plan 8.2 stage 3).
const (
	CapacityWarn     = 0.85
	CapacityCritical = 0.95
)

// Repo is what a run needs from the engine; *adapter.Client satisfies it.
type Repo interface {
	Create(ctx context.Context, name string, paths []string, o adapter.CreateOptions) (adapter.CreateResult, error)
	Prune(ctx context.Context, o adapter.PruneOptions) error
	Compact(ctx context.Context) error
	CheckRepository(ctx context.Context) error
	DeleteArchive(ctx context.Context, name string) error
	ListArchives(ctx context.Context) (adapter.Listing, error)
	ClearStaleLocks(ctx context.Context) (int, error)
}

// Usage is the destination's space.
type Usage struct{ Used, Total int64 }

// Fraction is the used share, 0 when unknown.
func (u Usage) Fraction() float64 {
	if u.Total <= 0 {
		return 0
	}
	return float64(u.Used) / float64(u.Total)
}

// Runner executes the run sequence of plan 8.2. Every collaborator is
// injected; optional ones may be nil and their stage is then skipped.
type Runner struct {
	Repo Repo
	// Lock takes the local run lock; ok=false means another run is active.
	Lock func() (unlock func(), ok bool, err error)
	// Avail probes and wakes the destination.
	Avail *Availability
	// Capacity reports the destination's space; Where names it in messages
	// (for example the dataset).
	Capacity func(ctx context.Context) (Usage, error)
	Where    string
	// Hooks runs a job hook (argv, no shell).
	Hooks func(ctx context.Context, argv []string) error
	// Index updates the search index after a run; failure is non-fatal.
	Index func(ctx context.Context) error
	State StateStore
	// Mounts returns the kernel mount table, for detecting an active borg mount.
	Mounts func() string
	// PathExists decides whether a source path is present.
	PathExists func(string) bool
	Now        func() time.Time
	Log        *slog.Logger
	// HookTimeout bounds each hook (default 15 minutes) so a stuck hook cannot
	// hold the run lock forever.
	HookTimeout time.Duration
}

// Stage names, in order.
const (
	StageLock      = "lock"
	StageProbe     = "probe"
	StageCapacity  = "capacity"
	StageSnapshot  = "snapshot"
	StageRetention = "retention"
	StageCompact   = "compact"
	StageVerify    = "verify"
	StageIndex     = "index"
	StageRecord    = "record"
)

// Stage outcome values.
const (
	StageOK       = "ok"
	StageFailed   = "failed"
	StageSkipped  = "skipped"
	StageDeferred = "deferred"
)

// StageResult is the outcome of one stage.
type StageResult struct {
	Stage, Status, Detail string
}

// JobResult is the outcome of one job.
type JobResult struct {
	Job      string
	Result   string // ResultOK, ResultWarning, ResultFailed, ResultSkipped
	Snapshot adapter.CreateResult
	Err      error
	Detail   string
}

// Report is everything a run did.
type Report struct {
	// Busy is set when another run held the lock; nothing else was done.
	Busy     bool
	Stages   []StageResult
	Jobs     []JobResult
	Warnings []string
	Exit     int
	// Fatal is the reason the run stopped before the per-job stage, if it did.
	Fatal error
}

func (r *Report) stage(name, status, detail string) {
	r.Stages = append(r.Stages, StageResult{name, status, detail})
}

func (r *Report) warn(format string, a ...any) {
	r.Warnings = append(r.Warnings, fmt.Sprintf(format, a...))
}

// raise lifts the exit code to code when it is more severe.
func (r *Report) raise(code int) {
	if code > r.Exit {
		r.Exit = code
	}
}

// exitFor maps an engine error to the exit code of plan 18.1.
func exitFor(err error) int {
	switch {
	case errors.Is(err, ErrUnreachable), errors.Is(err, adapter.KindUnreachable):
		return ExitUnreachable
	case errors.Is(err, adapter.KindAuth), errors.Is(err, adapter.KindLock), errors.Is(err, adapter.KindCorruption),
		errors.Is(err, adapter.KindCapacity), errors.Is(err, adapter.KindNotFound):
		return ExitRepo
	}
	return ExitPartial
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runner) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.New(slog.DiscardHandler)
}

// Run executes the sequence for jobs. Per-job failures never stop other
// jobs; the exit code reports the worst thing that happened.
func (r *Runner) Run(ctx context.Context, jobs []Job) (Report, error) {
	var rep Report
	if len(jobs) == 0 {
		rep.Exit, rep.Fatal = ExitConfig, ErrNoJobs
		return rep, nil
	}
	for _, j := range jobs {
		if err := j.Validate(); err != nil {
			rep.Exit, rep.Fatal = ExitConfig, err
			return rep, nil
		}
	}

	// 1. Local lock.
	if r.Lock != nil {
		unlock, ok, err := r.Lock()
		if err != nil {
			rep.Exit, rep.Fatal = ExitRepo, fmt.Errorf("cannot take the run lock: %w", err)
			return rep, nil
		}
		if !ok {
			rep.Busy = true
			rep.stage(StageLock, StageSkipped, "another run is active")
			return rep, nil
		}
		defer unlock()
	}
	rep.stage(StageLock, StageOK, "")

	// 2. Reachability, with wake.
	if r.Avail != nil {
		if err := r.Avail.Ensure(ctx); err != nil {
			if ctx.Err() != nil {
				return rep, ctx.Err()
			}
			rep.stage(StageProbe, StageFailed, err.Error())
			rep.Exit, rep.Fatal = ExitUnreachable, err
			return rep, nil
		}
	}
	rep.stage(StageProbe, StageOK, "")
	if r.Mounts != nil {
		for _, m := range BorgMounts(r.Mounts()) {
			rep.warn("a borg mount is active at %s; unmount it (fusermount -u) or this run may wait on its lock", m)
		}
	}

	// 3. Capacity.
	if r.Capacity != nil {
		u, err := r.Capacity(ctx)
		switch {
		case err != nil:
			rep.stage(StageCapacity, StageSkipped, "could not be determined: "+Excerpt(err.Error()))
		case u.Fraction() >= CapacityCritical:
			msg := fmt.Sprintf("%s is %.0f%% full; refusing to run (free space or prune first)", r.where(), u.Fraction()*100)
			rep.stage(StageCapacity, StageFailed, msg)
			rep.Exit, rep.Fatal = ExitRepo, errors.New(msg)
			return rep, nil
		case u.Fraction() >= CapacityWarn:
			rep.warn("%s is %.0f%% full", r.where(), u.Fraction()*100)
			rep.stage(StageCapacity, StageOK, "high usage")
		default:
			rep.stage(StageCapacity, StageOK, "")
		}
	} else {
		rep.stage(StageCapacity, StageSkipped, "not available for this destination")
	}

	// Clock skew from the newest existing snapshot.
	if l, err := r.Repo.ListArchives(ctx); err == nil {
		var newest time.Time
		for _, a := range l.Archives {
			if a.Time.After(newest) {
				newest = a.Time
			}
		}
		if d, bad := ClockSkew(newest, r.now()); bad {
			rep.warn("the newest snapshot is %s in this machine's future: a clock is wrong (snapshots stay valid)", d.Round(time.Second))
		}
	} else if ctx.Err() == nil {
		rep.warn("could not list snapshots: %s", Excerpt(err.Error()))
	}

	state, serr := r.State.Load()
	if serr != nil {
		rep.warn("%v; starting a fresh record", serr)
	}

	// 4. Snapshots, one job at a time.
	var made []Job
	for _, j := range jobs {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		res := r.runJob(ctx, j, &rep)
		rep.Jobs = append(rep.Jobs, res)
		r.record(&state, j, res)
		// Save after every job so an interruption never loses finished work.
		if err := r.saveJob(state, j.Name); err != nil {
			rep.warn("could not save the run record: %s", Excerpt(err.Error()))
		}
		switch res.Result {
		case ResultOK, ResultWarning:
			made = append(made, j)
		}
		if res.Result == ResultWarning || res.Result == ResultFailed || res.Result == ResultSkipped {
			rep.raise(ExitPartial)
		}
		if res.Result == ResultFailed {
			rep.raise(exitFor(res.Err))
		}
	}
	rep.stage(StageSnapshot, summarize(rep.Jobs), "")

	// 5. Retention, only for jobs that made a snapshot.
	retFailed := 0
	for _, j := range made {
		ret, _ := ParseRetention(j.WithDefaults().Retention) // validated above
		if err := r.Repo.Prune(ctx, ret.PruneOptions(j.Prefix())); err != nil {
			retFailed++
			rep.warn("retention for %s failed: %s", j.Name, Excerpt(err.Error()))
			rep.raise(exitFor(err))
		}
	}
	rep.stageIf(StageRetention, len(made) > 0, retFailed)

	// 6. Reclaim space.
	if len(made) > 0 {
		if err := r.Repo.Compact(ctx); err != nil {
			rep.stage(StageCompact, StageFailed, Excerpt(err.Error()))
			rep.warn("space reclamation failed: %s", Excerpt(err.Error()))
			rep.raise(exitFor(err))
		} else {
			rep.stage(StageCompact, StageOK, "")
		}
	} else {
		rep.stage(StageCompact, StageSkipped, "no snapshot was made")
	}

	// 7. Fast verification after every run.
	if err := r.Repo.CheckRepository(ctx); err != nil {
		rep.stage(StageVerify, StageFailed, Excerpt(err.Error()))
		rep.warn("repository check failed: %s", Excerpt(err.Error()))
		rep.raise(ExitRepo)
	} else {
		rep.stage(StageVerify, StageOK, "")
	}

	// 8. Index; never fatal.
	if r.Index == nil {
		rep.stage(StageIndex, StageSkipped, "")
	} else if err := r.Index(ctx); err != nil {
		rep.stage(StageIndex, StageDeferred, Excerpt(err.Error()))
	} else {
		rep.stage(StageIndex, StageOK, "")
	}

	// 9. Record.
	if err := r.saveJobs(state, jobs); err != nil {
		rep.stage(StageRecord, StageFailed, Excerpt(err.Error()))
		rep.warn("could not save the run record: %s", Excerpt(err.Error()))
	} else {
		rep.stage(StageRecord, StageOK, "")
	}
	return rep, ctx.Err()
}

// hook runs one hook under the hook timeout.
func (r *Runner) hook(ctx context.Context, argv []string) error {
	d := r.HookTimeout
	if d <= 0 {
		d = 15 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	return r.Hooks(ctx, argv)
}

func (r *Runner) saveJob(state State, name string) error {
	js := state.Jobs[name]
	return r.State.Update(func(s *State) { s.Jobs[name] = js })
}

func (r *Runner) saveJobs(state State, jobs []Job) error {
	return r.State.Update(func(s *State) {
		for _, j := range jobs {
			if js, ok := state.Jobs[j.Name]; ok {
				s.Jobs[j.Name] = js
			}
		}
	})
}

func (r *Runner) where() string {
	if r.Where != "" {
		return r.Where
	}
	return "the destination"
}

func (rep *Report) stageIf(name string, ran bool, failed int) {
	switch {
	case !ran:
		rep.stage(name, StageSkipped, "no snapshot was made")
	case failed > 0:
		rep.stage(name, StageFailed, fmt.Sprintf("%d job(s)", failed))
	default:
		rep.stage(name, StageOK, "")
	}
}

func summarize(js []JobResult) string {
	for _, j := range js {
		if j.Result == ResultFailed {
			return StageFailed
		}
	}
	return StageOK
}

// runJob makes one job's snapshot with its hooks and the recovery behaviors.
func (r *Runner) runJob(ctx context.Context, j Job, rep *Report) JobResult {
	j = j.WithDefaults()
	res := JobResult{Job: j.Name}
	exists := r.PathExists
	if exists == nil {
		exists = func(string) bool { return true }
	}
	present, missing := ExistingPaths(j.Paths, exists)
	if len(present) == 0 {
		res.Result = ResultSkipped
		res.Detail = fmt.Sprintf("none of its paths exist (%s); is a drive unmounted?", strings.Join(missing, ", "))
		rep.warn("job %s skipped: %s", j.Name, res.Detail)
		return res
	}
	for _, m := range missing {
		rep.warn("job %s: %s does not exist and is left out (is a drive unmounted?)", j.Name, m)
	}
	defer func() {
		if len(j.PostHook) > 0 && r.Hooks != nil {
			if err := r.hook(context.WithoutCancel(ctx), j.PostHook); err != nil {
				rep.warn("job %s: post-hook failed: %s", j.Name, Excerpt(err.Error()))
			}
		}
	}()
	if len(j.PreHook) > 0 && r.Hooks != nil {
		if err := r.hook(ctx, j.PreHook); err != nil {
			res.Result, res.Err = ResultFailed, fmt.Errorf("pre-hook failed: %w", err)
			return res
		}
	}

	name := j.SnapshotName(r.now())
	snap, err := r.Repo.Create(ctx, name, present, j.CreateOptions())
	if err != nil && errors.Is(err, adapter.KindUnreachable) && ctx.Err() == nil {
		// Network dropped mid-run (plan 19): recover the lock, discard the
		// partial snapshot, wait for the destination, retry once.
		r.log().Info("destination dropped during the job; recovering", "job", j.Name)
		snap, err = r.retryAfterDrop(ctx, j, name, present, rep)
	}
	if err != nil {
		res.Result, res.Err = ResultFailed, err
		return res
	}
	res.Snapshot = snap
	res.Result = ResultOK
	if snap.Warnings {
		res.Result = ResultWarning
		res.Detail = "some files could not be read"
	}
	return res
}

func (r *Runner) retryAfterDrop(ctx context.Context, j Job, name string, paths []string, rep *Report) (adapter.CreateResult, error) {
	if r.Avail != nil {
		if err := r.Avail.Ensure(ctx); err != nil {
			return adapter.CreateResult{}, err
		}
	}
	if n, err := r.Repo.ClearStaleLocks(ctx); err != nil {
		rep.warn("could not clear a stale lock: %s", Excerpt(err.Error()))
	} else if n > 0 {
		rep.warn("cleared %d stale lock(s) left by the dropped connection", n)
	}
	if l, err := r.Repo.ListArchives(ctx); err == nil {
		var names []string
		for _, a := range l.Archives {
			names = append(names, a.Name)
		}
		for _, p := range PartialSnapshots(names, j) {
			if err := r.Repo.DeleteArchive(ctx, p); err != nil {
				rep.warn("could not discard partial snapshot %s: %s", p, Excerpt(err.Error()))
			} else {
				rep.warn("discarded partial snapshot %s", p)
			}
		}
	}
	return r.Repo.Create(ctx, name, paths, j.CreateOptions())
}

// record updates the state record for one job's attempt.
func (r *Runner) record(st *State, j Job, res JobResult) {
	now := r.now().UTC()
	js := st.Jobs[j.Name]
	js.Job, js.LastAttempt, js.Result = j.Name, now, res.Result
	js.ExitCode = ExitOK
	js.Error = ""
	switch res.Result {
	case ResultOK, ResultWarning:
		js.LastSuccess = now
		js.DurationSecs = res.Snapshot.Duration.Seconds()
		js.Bytes = res.Snapshot.DedupSize
		js.SnapshotName, js.SnapshotID = res.Snapshot.Name, res.Snapshot.ID
		if res.Result == ResultWarning {
			js.ExitCode = ExitPartial
			js.Error = res.Detail
		}
	case ResultFailed:
		js.ExitCode = exitFor(res.Err)
		js.Error = Excerpt(res.Err.Error())
	case ResultSkipped:
		js.ExitCode = ExitPartial
		js.Error = Excerpt(res.Detail)
	}
	if st.Jobs == nil {
		st.Jobs = map[string]JobState{}
	}
	st.Jobs[j.Name] = js
}
