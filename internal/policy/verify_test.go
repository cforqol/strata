// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDueFollowsTheCadence(t *testing.T) {
	now := t0
	st := State{Verify: map[string]VerifyState{}}
	if got := Due(st, now); !reflect.DeepEqual(got, []Tier{TierDrill, TierFull}) {
		t.Fatalf("never verified: the drill and the full check are due, the full check covers the structure check: %v", got)
	}
	ran := func(tier Tier, ago time.Duration) {
		st.Verify[string(tier)] = VerifyState{LastRun: now.Add(-ago), Result: ResultOK}
	}
	ran(TierStructure, 2*24*time.Hour)
	ran(TierDrill, 2*24*time.Hour)
	ran(TierFull, 10*24*time.Hour)
	if got := Due(st, now); len(got) != 0 {
		t.Fatalf("all within cadence: %v", got)
	}
	ran(TierDrill, 8*24*time.Hour)
	if got := Due(st, now); !reflect.DeepEqual(got, []Tier{TierDrill}) {
		t.Fatalf("weekly drill: %v", got)
	}
	ran(TierDrill, time.Hour)
	ran(TierStructure, 7*24*time.Hour)
	if got := Due(st, now); !reflect.DeepEqual(got, []Tier{TierStructure}) {
		t.Fatalf("weekly structure (exactly a week counts as due): %v", got)
	}
	ran(TierStructure, time.Hour)
	ran(TierFull, 31*24*time.Hour)
	if got := Due(st, now); !reflect.DeepEqual(got, []Tier{TierFull}) {
		t.Fatalf("monthly full: %v", got)
	}
	// A failed tier counts as run: the cadence is about attempts, the failure is notified.
	st.Verify[string(TierFull)] = VerifyState{LastRun: now.Add(-time.Hour), Result: ResultFailed}
	if got := Due(st, now); len(got) != 0 {
		t.Fatalf("a failure is not retried hourly: %v", got)
	}
	if Cadence[TierStructure] != 7*24*time.Hour || Cadence[TierFull] != 30*24*time.Hour || Cadence[TierDrill] != 7*24*time.Hour {
		t.Error("plan 16: weekly structure, monthly full, weekly drill")
	}
}

type fakeVerifyRepo struct {
	calls     []string
	structure error
	full      error
}

func (f *fakeVerifyRepo) CheckRepository(context.Context) error {
	f.calls = append(f.calls, "structure")
	return f.structure
}
func (f *fakeVerifyRepo) CheckFull(context.Context) error {
	f.calls = append(f.calls, "full")
	return f.full
}

func TestVerifierRunsRecordsAndContinues(t *testing.T) {
	now := t0
	repo := &fakeVerifyRepo{full: errors.New("segment 7: checksum mismatch\nin repository")}
	drills := 0
	v := &Verifier{Repo: repo, State: StateStore{Path: filepath.Join(t.TempDir(), "s.json")}, Now: func() time.Time { now = now.Add(2 * time.Second); return now },
		Drill: func(context.Context) error { drills++; return nil }}
	res := v.Run(context.Background(), []Tier{TierDrill, TierStructure, TierFull})
	if len(res) != 3 || res[0].Result != ResultOK || res[1].Result != ResultOK || res[2].Result != ResultFailed || drills != 1 {
		t.Fatalf("%+v", res)
	}
	if res[0].Elapsed != 2*time.Second {
		t.Errorf("elapsed %v", res[0].Elapsed)
	}
	st, _ := v.State.Load()
	f := st.Verify["full"]
	if f.Result != ResultFailed || strings.Contains(f.Error, "\n") || !f.LastOK.IsZero() || f.LastRun.IsZero() {
		t.Fatalf("a failure records the attempt, never a success: %+v", f)
	}
	if o := st.Verify["structure"]; o.Result != ResultOK || o.LastOK.IsZero() || o.Error != "" {
		t.Fatalf("%+v", o)
	}
	// A later success clears the error and sets LastOK.
	repo.full = nil
	v.Run(context.Background(), []Tier{TierFull})
	st, _ = v.State.Load()
	if f := st.Verify["full"]; f.Result != ResultOK || f.Error != "" || f.LastOK.IsZero() {
		t.Fatalf("%+v", f)
	}
	// Unknown tiers and a missing drill are skipped, not crashed on.
	v.Drill = nil
	if res := v.Run(context.Background(), []Tier{TierDrill, "bogus"}); len(res) != 0 {
		t.Fatalf("%+v", res)
	}
	// A cancelled context stops the run but keeps what finished.
	ctx, cancel := context.WithCancel(context.Background())
	repo.calls = nil
	v.Drill = func(context.Context) error { cancel(); return nil }
	if res := v.Run(ctx, []Tier{TierDrill, TierStructure}); len(res) != 1 || len(repo.calls) != 0 {
		t.Fatalf("%+v %v", res, repo.calls)
	}
	// Verification results also reach the cadence.
	st, _ = v.State.Load()
	if got := Due(st, now); containsTier(got, TierDrill) {
		t.Errorf("the drill that just ran is not due: %v", got)
	}
}

func containsTier(ts []Tier, t Tier) bool {
	for _, x := range ts {
		if x == t {
			return true
		}
	}
	return false
}
