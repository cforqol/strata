// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/adapter"
)

type purgeRepo struct {
	has       map[string]bool // archive -> holds the path
	calls     []string
	delErr    error  // returned by DeleteArchive when set
	failAt    string // "recreate:NAME", "compact", "check"
	failCache bool
	failID    bool
	stay      bool // path survives the rewrite
	cancel    context.CancelFunc
	walkErr   error
}

func (f *purgeRepo) WalkEntries(_ context.Context, a, _ string, fn func(adapter.Entry) error) error {
	f.calls = append(f.calls, "walk:"+a)
	if f.walkErr != nil {
		return f.walkErr
	}
	if f.has[a] {
		return fn(adapter.Entry{Path: "x"})
	}
	return nil
}

func (f *purgeRepo) Recreate(_ context.Context, a string, _ []string) error {
	f.calls = append(f.calls, "recreate:"+a)
	if f.cancel != nil {
		f.cancel()
	}
	if f.failAt == "recreate:"+a {
		return errors.New("borg exploded")
	}
	if !f.stay {
		f.has[a] = false
	}
	return nil
}

func (f *purgeRepo) DeleteArchive(_ context.Context, a string) error {
	f.calls = append(f.calls, "delete:"+a)
	if f.delErr != nil {
		return f.delErr
	}
	if f.failAt == "delete:"+a {
		return errors.New("delete failed")
	}
	f.has[a] = false
	return nil
}

func (f *purgeRepo) RepositoryID(context.Context) (string, error) {
	if f.failID {
		return "", errors.New("repo locked")
	}
	return "abc123abc123abc123", nil
}

func (f *purgeRepo) DropLocalCache(context.Context, string) error {
	f.calls = append(f.calls, "dropcache")
	if f.failCache {
		return errors.New("cache busy")
	}
	return nil
}

func (f *purgeRepo) Compact(context.Context) error {
	f.calls = append(f.calls, "compact")
	if f.failAt == "compact" {
		return errors.New("compact failed")
	}
	return nil
}

func (f *purgeRepo) CheckRepository(context.Context) error {
	f.calls = append(f.calls, "check")
	if f.failAt == "check" {
		return errors.New("integrity error")
	}
	return nil
}

type purgeStore struct {
	calls                  []string
	snaps                  []string
	avail, used            int64
	failSnap, failRollback bool
	rollbackCtxErr         error
	spaceErr               error
}

func (s *purgeStore) Snapshot(_ context.Context, n string) error {
	s.calls = append(s.calls, "snapshot")
	if s.failSnap {
		return errors.New("zfs said no")
	}
	s.snaps = append(s.snaps, n)
	return nil
}

func (s *purgeStore) Rollback(ctx context.Context, n string) error {
	s.calls = append(s.calls, "rollback:"+n)
	s.rollbackCtxErr = ctx.Err()
	if s.failRollback {
		return errors.New("busy")
	}
	return nil
}

func (s *purgeStore) Destroy(_ context.Context, n string) error {
	s.calls = append(s.calls, "destroy:"+n)
	for i, x := range s.snaps {
		if x == n {
			s.snaps = append(s.snaps[:i], s.snaps[i+1:]...)
			break
		}
	}
	return nil
}

func (s *purgeStore) List(context.Context) ([]string, error) { return s.snaps, nil }
func (s *purgeStore) Space(context.Context) (int64, int64, error) {
	return s.avail, s.used, s.spaceErr
}

var purgeNow = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func newPurge() (PurgeDeps, *purgeRepo, *purgeStore) {
	r := &purgeRepo{has: map[string]bool{"a": true, "b": true, "c": false}}
	s := &purgeStore{avail: 100, used: 10}
	d := PurgeDeps{Repo: r, Store: s, Now: func() time.Time { return purgeNow },
		Archives: func(context.Context, string) ([]string, error) { return []string{"b", "a", "c", "a"}, nil }}
	return d, r, s
}

var okReq = PurgeRequest{Path: "home/.ssh/id_ed25519", Confirm: "home/.ssh/id_ed25519", Grace: 30 * 24 * time.Hour}

func TestPurgeHappyPathRunsStepsInOrder(t *testing.T) {
	d, r, s := newPurge()
	s.snaps = []string{SafetyPrefix + "20260101T000000Z", SafetyPrefix + "20260225T000000Z", "manual-keep"}
	var seen []int
	d.Progress = func(st PurgeStep) { seen = append(seen, st.N) }
	d.Reindex = func(context.Context) error { return nil }
	res, err := Purge(context.Background(), d, okReq)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(seen) != "[1 2 3 4 5 6 7 8]" {
		t.Errorf("steps %v", seen)
	}
	if res.Safety != SafetyPrefix+"20260301T120000Z" || strings.Join(res.Affected, ",") != "a,b" {
		t.Errorf("%+v", res)
	}
	want := "walk:a walk:b walk:c recreate:a recreate:b compact check walk:a walk:b"
	if got := strings.Join(r.calls, " "); got != want {
		t.Errorf("repo calls:\n%s\nwant\n%s", got, want)
	}
	if len(res.Expired) != 1 || res.Expired[0] != SafetyPrefix+"20260101T000000Z" {
		t.Errorf("expired %v (only grace-expired safety snapshots go)", res.Expired)
	}
	if !strings.Contains(strings.Join(s.snaps, ","), "manual-keep") || !strings.Contains(strings.Join(s.snaps, ","), res.Safety) {
		t.Errorf("remaining %v", s.snaps)
	}
}

func TestPurgeRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		mod  func(*PurgeDeps, *PurgeRequest)
		want error
	}{
		"append-only":   {func(d *PurgeDeps, _ *PurgeRequest) { d.AppendOnly = true }, ErrAppendOnly},
		"confirm":       {func(_ *PurgeDeps, r *PurgeRequest) { r.Confirm = "home/.ssh" }, ErrConfirm},
		"empty confirm": {func(_ *PurgeDeps, r *PurgeRequest) { r.Confirm = "" }, ErrConfirm},
		"mounted":       {func(d *PurgeDeps, _ *PurgeRequest) { d.Mounted = func() string { return "/mnt/borg" } }, ErrMounted},
		"no safety":     {func(d *PurgeDeps, _ *PurgeRequest) { d.Store = nil }, ErrNoSafetyNet},
	} {
		d, r, s := newPurge()
		req := okReq
		tc.mod(&d, &req)
		_, err := Purge(context.Background(), d, req)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", name, err)
		}
		if len(r.calls) != 0 || len(s.calls) != 0 {
			t.Errorf("%s: refusal must touch nothing: %v %v", name, r.calls, s.calls)
		}
	}
	for _, p := range []string{"", "/", ".", "a/../b", "a\nb", "a\x00b"} {
		d, _, _ := newPurge()
		if _, err := Purge(context.Background(), d, PurgeRequest{Path: p, Confirm: p}); err == nil {
			t.Errorf("%q must be refused", p)
		}
	}
}

func TestCleanPurgePath(t *testing.T) {
	if got, err := CleanPurgePath("/a//b/./c/"); err != nil || got != "a/b/c" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestPurgeFailureRollsBack(t *testing.T) {
	for _, at := range []string{"recreate:b", "compact", "check"} {
		d, r, s := newPurge()
		r.failAt = at
		res, err := Purge(context.Background(), d, okReq)
		if err == nil || !res.RolledBack || !strings.Contains(err.Error(), "restored") {
			t.Fatalf("%s: %v rolledback=%v", at, err, res.RolledBack)
		}
		if got := s.calls[len(s.calls)-1]; got != "rollback:"+res.Safety {
			t.Errorf("%s: last storage call %q", at, got)
		}
	}
}

func TestPurgeUnreadableRepositoryChangesNothing(t *testing.T) {
	d, r, s := newPurge()
	r.failID = true
	if _, err := Purge(context.Background(), d, okReq); err == nil || len(s.calls) != 0 {
		t.Fatalf("%v %v", err, s.calls)
	}
	if _, err := Forget(context.Background(), d, forgetReq); err == nil || len(s.calls) != 0 {
		t.Fatalf("%v %v", err, s.calls)
	}
}

func TestPurgeRollbackResetsClientCache(t *testing.T) {
	d, r, _ := newPurge()
	r.failAt = "check"
	if _, err := Purge(context.Background(), d, okReq); err == nil || r.calls[len(r.calls)-1] != "dropcache" {
		t.Fatalf("the cache must be reset after a rollback: %v %v", err, r.calls)
	}
	d, r, _ = newPurge()
	r.failAt, r.failCache = "check", true
	res, err := Purge(context.Background(), d, okReq)
	if err == nil || !res.RolledBack || !strings.Contains(err.Error(), "cache") {
		t.Fatalf("%v", err)
	}
}

func TestPurgePathStillPresentRollsBack(t *testing.T) {
	d, r, _ := newPurge()
	r.stay = true
	res, err := Purge(context.Background(), d, okReq)
	if err == nil || !res.RolledBack || !strings.Contains(err.Error(), "still holds") {
		t.Fatalf("%v %v", err, res.RolledBack)
	}
}

func TestPurgeInterruptStillRollsBackWithLiveContext(t *testing.T) {
	d, r, s := newPurge()
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	r.failAt = "recreate:a"
	res, err := Purge(ctx, d, okReq)
	if err == nil || !res.RolledBack {
		t.Fatalf("%v %v", err, res.RolledBack)
	}
	if s.rollbackCtxErr != nil {
		t.Errorf("rollback ran with a cancelled context: %v", s.rollbackCtxErr)
	}
}

func TestPurgeRollbackFailureIsLoud(t *testing.T) {
	d, r, s := newPurge()
	r.failAt = "compact"
	s.failRollback = true
	res, err := Purge(context.Background(), d, okReq)
	if err == nil || res.RolledBack || !strings.Contains(err.Error(), "rollback failed") || !strings.Contains(err.Error(), res.Safety) {
		t.Fatalf("%v", err)
	}
}

func TestPurgeBeforeRewriteChangesNothing(t *testing.T) {
	// Safety snapshot fails: nothing happens.
	d, r, s := newPurge()
	s.failSnap = true
	if _, err := Purge(context.Background(), d, okReq); err == nil || len(r.calls) != 0 {
		t.Fatalf("%v %v", err, r.calls)
	}
	// Too little space: safety snapshot is dropped again, no rewrite.
	d, r, s = newPurge()
	s.avail = 1
	res, err := Purge(context.Background(), d, okReq)
	if !errors.Is(err, ErrNoSpace) || res.RolledBack || len(s.snaps) != 0 || strings.Contains(strings.Join(r.calls, " "), "recreate") {
		t.Fatalf("%v %+v %v", err, res, s.snaps)
	}
	// Space measurement itself fails.
	d, _, s = newPurge()
	s.spaceErr = errors.New("ssh down")
	if _, err := Purge(context.Background(), d, okReq); err == nil {
		t.Fatal("space error must stop the purge")
	}
	// Repository cannot be walked.
	d, r, s = newPurge()
	r.walkErr = errors.New("repo locked")
	if _, err := Purge(context.Background(), d, okReq); err == nil || len(s.snaps) != 0 {
		t.Fatalf("%v %v", err, s.snaps)
	}
	// Candidate lookup fails.
	d, _, _ = newPurge()
	d.Archives = func(context.Context, string) ([]string, error) { return nil, errors.New("index broken") }
	if _, err := Purge(context.Background(), d, okReq); err == nil {
		t.Fatal("lookup error must stop the purge")
	}
}

func TestPurgeNothingFoundDropsSafetySnapshot(t *testing.T) {
	d, r, s := newPurge()
	r.has = map[string]bool{}
	res, err := Purge(context.Background(), d, okReq)
	if !errors.Is(err, ErrNothingToPurge) || res.Safety != "" || len(s.snaps) != 0 {
		t.Fatalf("%v %+v %v", err, res, s.snaps)
	}
}

func TestPurgeDryRunOnlyIdentifies(t *testing.T) {
	d, r, s := newPurge()
	d.Store = nil
	req := okReq
	req.DryRun = true
	res, err := Purge(context.Background(), d, req)
	if err != nil || strings.Join(res.Affected, ",") != "a,b" || len(s.calls) != 0 || strings.Contains(strings.Join(r.calls, " "), "recreate") {
		t.Fatalf("%v %+v %v", err, res, r.calls)
	}
}

func TestPurgeWithoutSafetyNetWhenAllowed(t *testing.T) {
	d, r, _ := newPurge()
	d.Store = nil
	d.LocalSpace = func() (int64, int64, error) { return 5, 10, nil }
	req := okReq
	req.AllowNoSafety = true
	if _, err := Purge(context.Background(), d, req); !errors.Is(err, ErrNoSpace) {
		t.Fatalf("local space check: %v", err)
	}
	d.LocalSpace = nil
	r.failAt = "compact"
	if _, err := Purge(context.Background(), d, req); err == nil || !strings.Contains(err.Error(), "no safety snapshot") {
		t.Fatalf("failure without a net must say so: %v", err)
	}
	d, _, _ = newPurge()
	d.Store = nil
	d.LocalSpace = func() (int64, int64, error) { return 0, 0, errors.New("statfs") }
	if _, err := Purge(context.Background(), d, req); err == nil {
		t.Fatal("space error")
	}
	d.LocalSpace = func() (int64, int64, error) { return 50, 10, nil }
	d.Reindex = func(context.Context) error { return errors.New("db locked") }
	res, err := Purge(context.Background(), d, req)
	if err != nil || res.Steps[len(res.Steps)-2].Status != "warning" {
		t.Fatalf("an index failure must only warn: %v %+v", err, res.Steps)
	}
}

type zrun struct {
	calls [][]string
	out   string
	err   error
}

func (z *zrun) run(_ context.Context, argv []string) ([]byte, error) {
	z.calls = append(z.calls, argv)
	return []byte(z.out), z.err
}

func TestZFSCommandsAndValidation(t *testing.T) {
	r := &zrun{}
	z := ZFS{Dataset: "tank/backups/laptop", Admin: []string{"ssh", "-o", "BatchMode=yes", "--", "root@nas"}, Run: r.run}
	ctx := context.Background()
	if err := z.Snapshot(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if err := z.Rollback(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if err := z.Destroy(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, c := range r.calls {
		got = append(got, strings.Join(c, " "))
	}
	want := []string{
		"ssh -o BatchMode=yes -- root@nas zfs snapshot tank/backups/laptop@s1",
		"ssh -o BatchMode=yes -- root@nas zfs rollback -r tank/backups/laptop@s1",
		"ssh -o BatchMode=yes -- root@nas zfs destroy tank/backups/laptop@s1",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("%q", got)
	}
	r.out = "tank/backups/laptop@a\ntank/backups/laptop@b\ntank/backups/laptop/child@c\n"
	names, err := z.List(ctx)
	if err != nil || strings.Join(names, ",") != "a,b" {
		t.Fatalf("%v %v", names, err)
	}
	r.out = "1000\t250\n"
	if a, u, err := z.Space(ctx); err != nil || a != 1000 || u != 250 {
		t.Fatalf("%d %d %v", a, u, err)
	}
	for _, bad := range []string{"1000", "x\ty", "-1\t5", ""} {
		r.out = bad
		if _, _, err := z.Space(ctx); err == nil {
			t.Errorf("%q must be rejected", bad)
		}
	}
	// Hostile names never reach a remote shell.
	for _, bad := range []string{"a b", "a;rm -rf /", "$(x)", "a@b", "", "-x", "a`b`"} {
		if z.Snapshot(ctx, bad) == nil || z.Rollback(ctx, bad) == nil || z.Destroy(ctx, bad) == nil {
			t.Errorf("snapshot name %q must be rejected", bad)
		}
	}
	for _, bad := range []string{"", "a b", "a/../b", "x;y", "-r"} {
		z2 := ZFS{Dataset: bad, Run: r.run}
		if z2.Snapshot(ctx, "s") == nil {
			t.Errorf("dataset %q must be rejected", bad)
		}
	}
	if (ZFS{Dataset: "t/a"}).Snapshot(ctx, "s") == nil {
		t.Error("no runner")
	}
	r.err = errors.New("permission denied")
	if z.Snapshot(ctx, "s") == nil {
		t.Error("runner errors surface")
	}
	if _, err := z.List(ctx); err == nil {
		t.Error("list error")
	}
	if _, _, err := z.Space(ctx); err == nil {
		t.Error("space error")
	}
}
