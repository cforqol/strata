// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"context"
	"time"
)

// Tier is one level of verification (plan 16).
type Tier string

// Verification tiers. The lock-and-consistency tier runs on every backup
// (run sequence stage 7); the three below run on a cadence.
const (
	// TierStructure is the repository structure check: metadata corruption, minutes.
	TierStructure Tier = "structure"
	// TierFull reads and verifies all data: bit rot and storage failure, hours.
	TierFull Tier = "full"
	// TierDrill restores a size-stratified sample: over-greedy exclusions and
	// unreadable data, minutes. The one that matters.
	TierDrill Tier = "drill"
)

// Cadence is how often each tier is due (plan 16).
var Cadence = map[Tier]time.Duration{
	TierStructure: 7 * 24 * time.Hour,
	TierFull:      30 * 24 * time.Hour,
	TierDrill:     7 * 24 * time.Hour,
}

// RetryAfterFailure is how soon a failed tier is due again.
const RetryAfterFailure = 24 * time.Hour

// VerifyState is what is remembered about one tier.
type VerifyState struct {
	LastRun time.Time `json:"last_run"`
	LastOK  time.Time `json:"last_ok"`
	Result  string    `json:"result"` // ResultOK or ResultFailed
	Error   string    `json:"error,omitempty"`
}

// Due lists the tiers whose cadence has elapsed since their last run (a tier
// that never ran is due). A due full verification also covers the structure
// check, which is then not run separately. Order: drill, structure, full, so
// the cheap and most telling checks come first.
func Due(st State, now time.Time) []Tier {
	due := map[Tier]bool{}
	for t, iv := range Cadence {
		vs := st.Verify[string(t)]
		last := vs.LastRun
		if vs.Result == ResultFailed && iv > RetryAfterFailure {
			iv = RetryAfterFailure // a failing check is tried again within a day
		}
		if last.IsZero() || last.After(now) || now.Sub(last) >= iv { // a record from the future (clock moved back) is due
			due[t] = true
		}
	}
	if due[TierFull] {
		delete(due, TierStructure)
	}
	var out []Tier
	for _, t := range []Tier{TierDrill, TierStructure, TierFull} {
		if due[t] {
			out = append(out, t)
		}
	}
	return out
}

// TierResult is one tier's outcome.
type TierResult struct {
	Tier    Tier
	Result  string
	Err     error
	Elapsed time.Duration
}

// VerifyRepo is what verification needs from the engine.
type VerifyRepo interface {
	CheckRepository(ctx context.Context) error
	CheckFull(ctx context.Context) error
}

// Verifier runs verification tiers and records the outcome.
type Verifier struct {
	Repo  VerifyRepo
	Drill func(ctx context.Context) error // restore drill; a verification failure is an error
	State StateStore
	Now   func() time.Time
}

func (v *Verifier) now() time.Time {
	if v.Now != nil {
		return v.Now()
	}
	return time.Now()
}

// Run executes the tiers in order. A failing tier does not stop the others
// and is recorded with a bounded error excerpt; a cancelled context stops the
// run (finished tiers stay recorded).
func (v *Verifier) Run(ctx context.Context, tiers []Tier) []TierResult {
	var out []TierResult
	for _, t := range tiers {
		if ctx.Err() != nil {
			break
		}
		start := v.now()
		var err error
		switch t {
		case TierStructure:
			err = v.Repo.CheckRepository(ctx)
		case TierFull:
			err = v.Repo.CheckFull(ctx)
		case TierDrill:
			if v.Drill == nil {
				continue
			}
			err = v.Drill(ctx)
		default:
			continue
		}
		if ctx.Err() != nil {
			break // an interrupted check says nothing about the repository: record and report nothing
		}
		end := v.now()
		r := TierResult{Tier: t, Result: ResultOK, Err: err, Elapsed: end.Sub(start)}
		if err != nil {
			r.Result = ResultFailed
		}
		_ = v.State.Update(func(st *State) { // advisory record; after every tier so an interruption keeps finished work
			if st.Verify == nil {
				st.Verify = map[string]VerifyState{}
			}
			apply := func(tier Tier, e error) {
				vs := st.Verify[string(tier)]
				vs.LastRun, vs.Error = end.UTC(), ""
				if e != nil {
					vs.Result, vs.Error = ResultFailed, Excerpt(e.Error())
				} else {
					vs.Result, vs.LastOK = ResultOK, end.UTC()
				}
				st.Verify[string(tier)] = vs
			}
			apply(t, err)
			if t == TierFull && err == nil {
				apply(TierStructure, nil) // reading everything includes the structure check
			}
		})
		out = append(out, r)
	}
	return out
}
