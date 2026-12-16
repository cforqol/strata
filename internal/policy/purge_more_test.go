// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"context"
	"errors"
	"testing"
	"time"
)

type listStore struct {
	purgeStore
	listErr     error
	destroyFail bool
}

func (l *listStore) List(context.Context) ([]string, error) {
	if l.listErr != nil {
		return nil, l.listErr
	}
	return l.snaps, nil
}

func (l *listStore) Destroy(ctx context.Context, n string) error {
	if l.destroyFail {
		return errors.New("busy")
	}
	return l.purgeStore.Destroy(ctx, n)
}

func TestExpireOnlyRemovesOwnExpiredSnapshots(t *testing.T) {
	now := purgeNow
	old := SafetyPrefix + now.Add(-48*time.Hour).Format("20060102T150405Z")
	young := SafetyPrefix + now.Add(-time.Hour).Format("20060102T150405Z")
	s := &listStore{purgeStore: purgeStore{snaps: []string{old, young, "manual", SafetyPrefix + "not-a-time", "keepme"}}}
	d := PurgeDeps{Store: s}
	gone := d.expire(context.Background(), 24*time.Hour, now, "keepme")
	if len(gone) != 1 || gone[0] != old {
		t.Errorf("only the expired safety snapshot goes: %v", gone)
	}
	s.listErr = errors.New("ssh down")
	if got := d.expire(context.Background(), time.Hour, now, ""); got != nil {
		t.Errorf("a failing listing removes nothing: %v", got)
	}
	s.listErr = nil
	s.snaps = []string{old}
	s.destroyFail = true
	if got := d.expire(context.Background(), time.Hour, now, ""); len(got) != 0 {
		t.Errorf("a failed destroy is not reported as removed: %v", got)
	}
}

func TestPurgeAndForgetHoldTheRunLock(t *testing.T) {
	for name, run := range map[string]func(PurgeDeps) error{
		"purge":  func(d PurgeDeps) error { _, err := Purge(context.Background(), d, okReq); return err },
		"forget": func(d PurgeDeps) error { _, err := Forget(context.Background(), d, forgetReq); return err },
	} {
		d, r, s := newPurge()
		d.Lock = func() (func(), bool, error) { return nil, false, nil }
		if err := run(d); !errors.Is(err, ErrBusy) || len(r.calls) != 0 || len(s.calls) != 0 {
			t.Errorf("%s while busy: %v %v %v", name, err, r.calls, s.calls)
		}
		d.Lock = func() (func(), bool, error) { return nil, false, errors.New("disk full") }
		if err := run(d); err == nil || errors.Is(err, ErrBusy) {
			t.Errorf("%s with a lock error: %v", name, err)
		}
		released := false
		d.Lock = func() (func(), bool, error) { return func() { released = true }, true, nil }
		if err := run(d); err != nil || !released {
			t.Errorf("%s: %v released=%v", name, err, released)
		}
		released = false
		r.failAt = "check"
		if err := run(d); err == nil || !released {
			t.Errorf("%s: the lock must be released after a failure too: %v", name, err)
		}
	}
}
