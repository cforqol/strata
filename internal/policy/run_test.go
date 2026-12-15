// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/adapter"
)

type fakeRepo struct {
	calls     []string
	createErr map[string][]error // per snapshot-name prefix: errors to return in order
	archives  []adapter.ArchiveInfo
	warnings  bool
	pruneErr  error
	compErr   error
	checkErr  error
	locks     int
	deleted   []string
	created   []string
}

func (f *fakeRepo) rec(s string) { f.calls = append(f.calls, s) }

func (f *fakeRepo) Create(_ context.Context, name string, paths []string, o adapter.CreateOptions) (adapter.CreateResult, error) {
	f.rec("create " + name + " " + strings.Join(paths, ","))
	f.created = append(f.created, name)
	job, _, _ := strings.Cut(name, "-")
	if errs := f.createErr[job]; len(errs) > 0 {
		f.createErr[job] = errs[1:]
		if errs[0] != nil {
			return adapter.CreateResult{}, errs[0]
		}
	}
	return adapter.CreateResult{Name: name, ID: "id-" + name, Duration: 3 * time.Second, DedupSize: 1234, Warnings: f.warnings}, nil
}
func (f *fakeRepo) Prune(_ context.Context, o adapter.PruneOptions) error {
	f.rec("prune " + o.Prefix)
	return f.pruneErr
}
func (f *fakeRepo) Compact(context.Context) error { f.rec("compact"); return f.compErr }
func (f *fakeRepo) CheckRepository(context.Context) error {
	f.rec("check")
	return f.checkErr
}
func (f *fakeRepo) DeleteArchive(_ context.Context, n string) error {
	f.rec("delete " + n)
	f.deleted = append(f.deleted, n)
	return nil
}
func (f *fakeRepo) ListArchives(context.Context) (adapter.Listing, error) {
	return adapter.Listing{Archives: f.archives}, nil
}
func (f *fakeRepo) ClearStaleLocks(context.Context) (int, error) {
	f.rec("unlock")
	return f.locks, nil
}

func unreachable() error {
	return &adapter.Error{Kind: adapter.KindUnreachable, Op: "create", Msg: "connection reset"}
}

func newRunner(t *testing.T, repo *fakeRepo) *Runner {
	t.Helper()
	return &Runner{Repo: repo, State: StateStore{Path: filepath.Join(t.TempDir(), "state.json")},
		Now: func() time.Time { return t0 }, PathExists: func(string) bool { return true }}
}

func jobs(names ...string) []Job {
	var out []Job
	for _, n := range names {
		out = append(out, Job{Name: n, Paths: []string{"/data/" + n}})
	}
	return out
}

func TestRunHappyPathStageOrder(t *testing.T) {
	repo := &fakeRepo{}
	r := newRunner(t, repo)
	indexed := false
	r.Index = func(context.Context) error { indexed = true; return nil }
	rep, err := r.Run(context.Background(), jobs("a", "b"))
	if err != nil || rep.Exit != ExitOK || rep.Busy {
		t.Fatalf("%+v %v", rep, err)
	}
	want := "create a-20241122T120000Z /data/a|create b-20241122T120000Z /data/b|prune a-|prune b-|compact|check"
	if got := strings.Join(repo.calls, "|"); got != want {
		t.Fatalf("calls\n got %s\nwant %s", got, want)
	}
	var stages []string
	for _, s := range rep.Stages {
		stages = append(stages, s.Stage+":"+s.Status)
	}
	if got := strings.Join(stages, " "); got != "lock:ok probe:ok capacity:skipped snapshot:ok retention:ok compact:ok verify:ok index:ok record:ok" {
		t.Fatalf("stages %s", got)
	}
	if !indexed {
		t.Error("index stage not run")
	}
	st, _ := r.State.Load()
	a := st.Jobs["a"]
	if a.Result != ResultOK || a.Bytes != 1234 || a.SnapshotID != "id-a-20241122T120000Z" || a.DurationSecs != 3 || !a.LastSuccess.Equal(t0) || a.ExitCode != 0 {
		t.Fatalf("state %+v", a)
	}
}

func TestRunJobFailureContinuesAndKeepsLastSuccess(t *testing.T) {
	repo := &fakeRepo{createErr: map[string][]error{"a": {&adapter.Error{Kind: adapter.KindUnknown, Op: "create", Msg: "disk read error\nwith detail"}}}}
	r := newRunner(t, repo)
	// Seed an earlier success for a.
	_ = r.State.Save(State{Jobs: map[string]JobState{"a": {Job: "a", LastSuccess: t0.Add(-24 * time.Hour), Result: ResultOK}}})
	rep, err := r.Run(context.Background(), jobs("a", "b"))
	if err != nil || rep.Exit != ExitPartial {
		t.Fatalf("exit %d %v", rep.Exit, err)
	}
	if rep.Jobs[0].Result != ResultFailed || rep.Jobs[1].Result != ResultOK {
		t.Fatalf("jobs %+v", rep.Jobs)
	}
	if strings.Contains(strings.Join(repo.calls, "|"), "prune a-") || !strings.Contains(strings.Join(repo.calls, "|"), "prune b-") {
		t.Errorf("retention must only run for jobs that made a snapshot: %v", repo.calls)
	}
	st, _ := r.State.Load()
	a := st.Jobs["a"]
	if a.Result != ResultFailed || !a.LastSuccess.Equal(t0.Add(-24*time.Hour)) || !a.LastAttempt.Equal(t0) || strings.Contains(a.Error, "\n") || a.ExitCode != ExitPartial {
		t.Fatalf("state must keep the last success and bound the error: %+v", a)
	}
}

func TestRunExitCodes(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"auth":        {&adapter.Error{Kind: adapter.KindAuth, Op: "create"}, ExitRepo},
		"corruption":  {&adapter.Error{Kind: adapter.KindCorruption, Op: "create"}, ExitRepo},
		"capacity":    {&adapter.Error{Kind: adapter.KindCapacity, Op: "create"}, ExitRepo},
		"other":       {errors.New("weird"), ExitPartial},
		"unreachable": {nil, ExitOK}, // handled by the retry test
	} {
		if tc.err == nil {
			continue
		}
		repo := &fakeRepo{createErr: map[string][]error{"a": {tc.err}}}
		rep, _ := newRunner(t, repo).Run(context.Background(), jobs("a"))
		if rep.Exit != tc.want {
			t.Errorf("%s: exit %d, want %d", name, rep.Exit, tc.want)
		}
	}
	rep, _ := newRunner(t, &fakeRepo{}).Run(context.Background(), nil)
	if rep.Exit != ExitConfig || !errors.Is(rep.Fatal, ErrNoJobs) {
		t.Errorf("no jobs: %+v", rep)
	}
	rep, _ = newRunner(t, &fakeRepo{}).Run(context.Background(), []Job{{Name: "BAD", Paths: []string{"/x"}}})
	if rep.Exit != ExitConfig || rep.Fatal == nil {
		t.Errorf("invalid job: %+v", rep)
	}
	warn := &fakeRepo{warnings: true}
	rep, _ = newRunner(t, warn).Run(context.Background(), jobs("a"))
	if rep.Exit != ExitPartial || rep.Jobs[0].Result != ResultWarning {
		t.Errorf("warnings must be partial: %+v", rep)
	}
	chk := &fakeRepo{checkErr: &adapter.Error{Kind: adapter.KindCorruption, Op: "check", Msg: "segment 3 missing"}}
	rep, _ = newRunner(t, chk).Run(context.Background(), jobs("a"))
	if rep.Exit != ExitRepo || !strings.Contains(strings.Join(rep.Warnings, "|"), "repository check failed") {
		t.Errorf("failed verification: %+v", rep)
	}
	prune := &fakeRepo{pruneErr: errors.New("boom"), compErr: &adapter.Error{Kind: adapter.KindLock, Op: "compact"}}
	rep, _ = newRunner(t, prune).Run(context.Background(), jobs("a"))
	if rep.Exit != ExitRepo || len(rep.Warnings) < 2 {
		t.Errorf("retention and compact failures continue and are reported: %+v", rep)
	}
}

func TestRunLockBusyExitsCleanly(t *testing.T) {
	repo := &fakeRepo{}
	r := newRunner(t, repo)
	r.Lock = func() (func(), bool, error) { return nil, false, nil }
	rep, err := r.Run(context.Background(), jobs("a"))
	if err != nil || !rep.Busy || rep.Exit != ExitOK || len(repo.calls) != 0 {
		t.Fatalf("%+v %v %v", rep, err, repo.calls)
	}
	unlocked := false
	r.Lock = func() (func(), bool, error) { return func() { unlocked = true }, true, nil }
	if rep, _ := r.Run(context.Background(), jobs("a")); rep.Exit != ExitOK || !unlocked {
		t.Errorf("lock must be released: %+v", rep)
	}
	r.Lock = func() (func(), bool, error) { return nil, false, errors.New("read-only filesystem") }
	if rep, _ := r.Run(context.Background(), jobs("a")); rep.Exit != ExitRepo || rep.Fatal == nil {
		t.Errorf("lock error: %+v", rep)
	}
}

func TestRunUnreachableAbortsBeforeAnyWork(t *testing.T) {
	repo := &fakeRepo{}
	r := newRunner(t, repo)
	clk := &fakeClock{now: t0}
	r.Avail = &Availability{Probe: func(context.Context) error { return errors.New("down") }, Sleep: clk.Sleep, Now: clk.Now,
		Interval: time.Second, Timeout: 3 * time.Second}
	rep, err := r.Run(context.Background(), jobs("a"))
	if err != nil || rep.Exit != ExitUnreachable || !errors.Is(rep.Fatal, ErrUnreachable) || len(repo.calls) != 0 {
		t.Fatalf("%+v %v %v", rep, err, repo.calls)
	}
}

func TestRunCapacityThresholds(t *testing.T) {
	for name, tc := range map[string]struct {
		used, total int64
		wantExit    int
		wantWarn    bool
		wantRan     bool
	}{
		"fine":     {50, 100, ExitOK, false, true},
		"warn":     {90, 100, ExitOK, true, true},
		"critical": {96, 100, ExitRepo, false, false},
	} {
		repo := &fakeRepo{}
		r := newRunner(t, repo)
		r.Where = "dataset tank/backups"
		r.Capacity = func(context.Context) (Usage, error) { return Usage{Used: tc.used, Total: tc.total}, nil }
		rep, _ := r.Run(context.Background(), jobs("a"))
		warned := strings.Contains(strings.Join(rep.Warnings, "|"), "dataset tank/backups is 90% full")
		if rep.Exit != tc.wantExit || warned != tc.wantWarn || (len(repo.calls) > 0) != tc.wantRan {
			t.Errorf("%s: exit %d warned %v ran %v (%+v)", name, rep.Exit, warned, len(repo.calls) > 0, rep)
		}
		if name == "critical" && (rep.Fatal == nil || !strings.Contains(rep.Fatal.Error(), "dataset tank/backups is 96% full")) {
			t.Errorf("critical must be reported in terms of the destination dataset: %v", rep.Fatal)
		}
	}
	r := newRunner(t, &fakeRepo{})
	r.Capacity = func(context.Context) (Usage, error) { return Usage{}, errors.New("no statfs") }
	if rep, _ := r.Run(context.Background(), jobs("a")); rep.Exit != ExitOK || rep.Stages[2].Status != StageSkipped {
		t.Errorf("unknown capacity must not block: %+v", rep.Stages)
	}
}

func TestRunNetworkDropRecoversAndRetriesOnce(t *testing.T) {
	repo := &fakeRepo{
		createErr: map[string][]error{"a": {unreachable()}},
		archives:  []adapter.ArchiveInfo{{Name: "a-old"}, {Name: "a-20241122T120000Z.checkpoint"}, {Name: "b-1.checkpoint"}},
		locks:     1,
	}
	r := newRunner(t, repo)
	probes := 0
	clk := &fakeClock{now: t0}
	r.Avail = &Availability{Probe: func(context.Context) error { probes++; return nil }, Sleep: clk.Sleep, Now: clk.Now, Interval: time.Second, Timeout: time.Minute}
	rep, err := r.Run(context.Background(), jobs("a"))
	if err != nil || rep.Exit != ExitOK || rep.Jobs[0].Result != ResultOK {
		t.Fatalf("%+v %v", rep, err)
	}
	if got := strings.Join(repo.calls, "|"); !strings.HasPrefix(got, "create a-20241122T120000Z /data/a|unlock|delete a-20241122T120000Z.checkpoint|create a-20241122T120000Z") {
		t.Fatalf("recovery order: %s", got)
	}
	if len(repo.deleted) != 1 || probes != 2 {
		t.Errorf("only this job's partial snapshot is discarded and the destination re-probed: %v probes=%d", repo.deleted, probes)
	}
	w := strings.Join(rep.Warnings, "|")
	if !strings.Contains(w, "cleared 1 stale lock") || !strings.Contains(w, "discarded partial snapshot") {
		t.Errorf("recovery must be reported: %s", w)
	}
	// A second drop is not retried again.
	repo = &fakeRepo{createErr: map[string][]error{"a": {unreachable(), unreachable()}}}
	rep, _ = newRunner(t, repo).Run(context.Background(), jobs("a"))
	if rep.Jobs[0].Result != ResultFailed || rep.Exit != ExitUnreachable || len(repo.created) != 2 {
		t.Errorf("retry exactly once: %+v created=%v", rep, repo.created)
	}
	// The destination does not come back: the job fails as unreachable.
	repo = &fakeRepo{createErr: map[string][]error{"a": {unreachable()}}}
	r = newRunner(t, repo)
	n := 0
	r.Avail = &Availability{Probe: func(context.Context) error {
		n++
		if n > 1 {
			return errors.New("still down")
		}
		return nil
	}, Sleep: clk.Sleep, Now: clk.Now, Interval: time.Second, Timeout: 2 * time.Second}
	rep, _ = r.Run(context.Background(), jobs("a"))
	if rep.Exit != ExitUnreachable || len(repo.created) != 1 {
		t.Errorf("no retry without the destination: %+v", rep)
	}
}

func TestRunSkipsJobWithUnmountedPaths(t *testing.T) {
	repo := &fakeRepo{}
	r := newRunner(t, repo)
	r.PathExists = func(p string) bool { return !strings.HasPrefix(p, "/media/usb") }
	js := []Job{
		{Name: "usb", Paths: []string{"/media/usb/data"}},
		{Name: "mixed", Paths: []string{"/home/u", "/media/usb/more"}},
	}
	rep, _ := r.Run(context.Background(), js)
	if rep.Jobs[0].Result != ResultSkipped || rep.Jobs[1].Result != ResultOK || rep.Exit != ExitPartial {
		t.Fatalf("%+v", rep.Jobs)
	}
	for _, c := range repo.calls {
		if strings.HasPrefix(c, "create usb-") || strings.Contains(c, "/media/usb") {
			t.Errorf("unmounted drive was backed up: %s", c)
		}
	}
	if w := strings.Join(rep.Warnings, "|"); !strings.Contains(w, "job usb skipped") || !strings.Contains(w, "/media/usb/more does not exist") {
		t.Errorf("warnings: %s", w)
	}
	st, _ := r.State.Load()
	if st.Jobs["usb"].Result != ResultSkipped || st.Jobs["usb"].Error == "" {
		t.Errorf("skip must be recorded: %+v", st.Jobs["usb"])
	}
}

func TestRunHooks(t *testing.T) {
	repo := &fakeRepo{}
	r := newRunner(t, repo)
	var ran []string
	r.Hooks = func(_ context.Context, argv []string) error {
		ran = append(ran, strings.Join(argv, " "))
		if argv[0] == "fail" {
			return errors.New("exit status 1")
		}
		return nil
	}
	js := []Job{
		{Name: "a", Paths: []string{"/a"}, PreHook: []string{"pre", "a"}, PostHook: []string{"post", "a"}},
		{Name: "b", Paths: []string{"/b"}, PreHook: []string{"fail", "b"}, PostHook: []string{"post", "b"}},
		{Name: "c", Paths: []string{"/c"}, PostHook: []string{"fail", "c"}},
	}
	rep, _ := r.Run(context.Background(), js)
	if got := strings.Join(ran, "|"); got != "pre a|post a|fail b|post b|fail c" {
		t.Fatalf("hook order %s", got)
	}
	if rep.Jobs[0].Result != ResultOK || rep.Jobs[1].Result != ResultFailed || !strings.Contains(rep.Jobs[1].Err.Error(), "pre-hook failed") || rep.Jobs[2].Result != ResultOK {
		t.Fatalf("results %+v", rep.Jobs)
	}
	if strings.Contains(strings.Join(repo.calls, "|"), "create b-") {
		t.Error("a failed pre-hook must skip the snapshot")
	}
	if !strings.Contains(strings.Join(rep.Warnings, "|"), "post-hook failed") {
		t.Error("post-hook failure only warns")
	}
}

func TestRunWarnsOnMountAndClockSkewAndBadState(t *testing.T) {
	repo := &fakeRepo{archives: []adapter.ArchiveInfo{{Name: "x", Time: t0.Add(time.Hour)}}}
	r := newRunner(t, repo)
	r.Mounts = func() string { return "borgfs /mnt/b fuse.borgfs rw 0 0\n" }
	if err := (StateStore{Path: r.State.Path}).Save(State{}); err != nil {
		t.Fatal(err)
	}
	if err := writeBad(r.State.Path); err != nil {
		t.Fatal(err)
	}
	rep, _ := r.Run(context.Background(), jobs("a"))
	w := strings.Join(rep.Warnings, "|")
	for _, want := range []string{"borg mount is active at /mnt/b", "clock is wrong", "state file unreadable"} {
		if !strings.Contains(w, want) {
			t.Errorf("missing warning %q in %s", want, w)
		}
	}
	if rep.Exit != ExitOK {
		t.Errorf("warnings alone do not fail the run: %d", rep.Exit)
	}
}

func TestRunIndexFailureIsDeferred(t *testing.T) {
	r := newRunner(t, &fakeRepo{})
	r.Index = func(context.Context) error { return errors.New("database is locked") }
	rep, _ := r.Run(context.Background(), jobs("a"))
	if rep.Exit != ExitOK || rep.Stages[len(rep.Stages)-2].Status != StageDeferred {
		t.Fatalf("index failure is non-fatal and deferred: %+v", rep.Stages)
	}
}

func TestRunStateSaveFailureIsReported(t *testing.T) {
	r := newRunner(t, &fakeRepo{})
	r.State = StateStore{Path: filepath.Join(t.TempDir(), "file", "state.json")}
	if err := writeBad(filepath.Dir(r.State.Path)); err != nil { // a file where the directory should be
		t.Fatal(err)
	}
	rep, _ := r.Run(context.Background(), jobs("a"))
	if rep.Stages[len(rep.Stages)-1].Status != StageFailed {
		t.Fatalf("stages %+v", rep.Stages)
	}
}

func TestRunCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := newRunner(t, &fakeRepo{})
	if _, err := r.Run(ctx, jobs("a")); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestRunSavesRecordAfterEveryJobEvenWhenInterrupted(t *testing.T) {
	repo := &fakeRepo{}
	r := newRunner(t, repo)
	ctx, cancel := context.WithCancel(context.Background())
	r.Hooks = func(_ context.Context, argv []string) error {
		if argv[0] == "stop" {
			cancel() // the user presses Ctrl-C after the first job finished
		}
		return nil
	}
	js := []Job{{Name: "a", Paths: []string{"/a"}, PostHook: []string{"stop"}}, {Name: "b", Paths: []string{"/b"}}}
	if _, err := r.Run(ctx, js); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	st, _ := r.State.Load()
	if st.Jobs["a"].Result != ResultOK || st.Jobs["b"].Job != "" {
		t.Fatalf("finished work must be recorded, unstarted work not: %+v", st.Jobs)
	}
}

func TestRunHookTimeout(t *testing.T) {
	r := newRunner(t, &fakeRepo{})
	r.HookTimeout = 20 * time.Millisecond
	r.Hooks = func(ctx context.Context, argv []string) error {
		<-ctx.Done()
		return ctx.Err()
	}
	rep, _ := r.Run(context.Background(), []Job{{Name: "a", Paths: []string{"/a"}, PreHook: []string{"hang"}}})
	if rep.Jobs[0].Result != ResultFailed || !errors.Is(rep.Jobs[0].Err, context.DeadlineExceeded) {
		t.Fatalf("a stuck hook must time out and fail the job: %+v", rep.Jobs[0])
	}
}
