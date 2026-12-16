// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/adapter"
)

var forgetReq = ForgetRequest{Snapshot: "a", Confirm: "a", Grace: 24 * time.Hour}

func TestForgetHappyPath(t *testing.T) {
	d, r, s := newPurge()
	s.snaps = []string{SafetyPrefix + "20200101T000000Z"}
	d.Reindex = func(context.Context) error { return nil }
	res, err := Forget(context.Background(), d, forgetReq)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.calls, " "); got != "delete:a compact check" {
		t.Errorf("calls %s", got)
	}
	if res.Safety == "" || len(res.Expired) != 1 {
		t.Errorf("%+v", res)
	}
}

func TestForgetRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		mod  func(*PurgeDeps, *ForgetRequest)
		want error
	}{
		"append-only": {func(d *PurgeDeps, _ *ForgetRequest) { d.AppendOnly = true }, ErrAppendOnly},
		"confirm":     {func(_ *PurgeDeps, r *ForgetRequest) { r.Confirm = "b" }, ErrConfirm},
		"mounted":     {func(d *PurgeDeps, _ *ForgetRequest) { d.Mounted = func() string { return "x" } }, ErrMounted},
		"no safety":   {func(d *PurgeDeps, _ *ForgetRequest) { d.Store = nil }, ErrNoSafetyNet},
	} {
		d, r, s := newPurge()
		req := forgetReq
		tc.mod(&d, &req)
		if _, err := Forget(context.Background(), d, req); !errors.Is(err, tc.want) || len(r.calls)+len(s.calls) != 0 {
			t.Errorf("%s: %v %v %v", name, err, r.calls, s.calls)
		}
	}
	for _, bad := range []string{"", "a/b", "a\nb"} {
		d, _, _ := newPurge()
		if _, err := Forget(context.Background(), d, ForgetRequest{Snapshot: bad, Confirm: bad}); err == nil {
			t.Errorf("%q", bad)
		}
	}
}

func TestForgetFailuresRollBack(t *testing.T) {
	for _, at := range []string{"delete:a", "compact", "check"} {
		d, r, s := newPurge()
		r.failAt = at
		res, err := Forget(context.Background(), d, forgetReq)
		if err == nil || !res.RolledBack || s.calls[len(s.calls)-1] != "rollback:"+res.Safety {
			t.Errorf("%s: %v %+v", at, err, res)
		}
	}
	d, r, s := newPurge()
	s.failSnap = true
	if _, err := Forget(context.Background(), d, forgetReq); err == nil || len(r.calls) != 0 {
		t.Errorf("safety snapshot failure must stop: %v", err)
	}
}

func TestForgetWithoutSafetyNetWhenAllowed(t *testing.T) {
	d, r, _ := newPurge()
	d.Store = nil
	d.Reindex = func(context.Context) error { return errors.New("locked") }
	req := forgetReq
	req.AllowNoSafety = true
	res, err := Forget(context.Background(), d, req)
	if err != nil || res.Steps[0].Status != "skipped" || res.Steps[len(res.Steps)-1].Status != "warning" {
		t.Fatalf("%v %+v", err, res.Steps)
	}
	r.failAt = "delete:a"
	if _, err := Forget(context.Background(), d, req); err == nil || !strings.Contains(err.Error(), "no safety snapshot") {
		t.Errorf("%v", err)
	}
}

// A borg lock timeout changed nothing, so it must not roll the dataset back
// (which would also destroy newer storage snapshots).
func TestForgetLockFailureDoesNotRollBack(t *testing.T) {
	d, r, s := newPurge()
	r.delErr = &adapter.Error{Kind: adapter.KindLock, Op: "delete"}
	res, err := Forget(context.Background(), d, forgetReq)
	if err == nil || res.RolledBack {
		t.Fatalf("%v %+v", err, res)
	}
	for _, c := range s.calls {
		if strings.HasPrefix(c, "rollback") {
			t.Fatalf("rolled back after a lock timeout: %v", s.calls)
		}
	}
}

// A mount that appears while waiting for the run lock is still caught.
func TestPurgeAndForgetRecheckMountAfterLock(t *testing.T) {
	for name, run := range map[string]func(PurgeDeps) error{
		"forget": func(d PurgeDeps) error { _, err := Forget(context.Background(), d, forgetReq); return err },
		"purge":  func(d PurgeDeps) error { _, err := Purge(context.Background(), d, okReq); return err },
	} {
		d, r, _ := newPurge()
		mounted := false
		d.Mounted = func() string {
			if mounted {
				return "borg mount"
			}
			return ""
		}
		d.Lock = func() (func(), bool, error) { mounted = true; return func() {}, true, nil }
		if err := run(d); !errors.Is(err, ErrMounted) || len(r.calls) != 0 {
			t.Errorf("%s: %v %v", name, err, r.calls)
		}
	}
}
