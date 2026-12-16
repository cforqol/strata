// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/borgtest"
)

func TestIntegrationRecreateRemovesPathKeepsNameAndTime(t *testing.T) {
	t.Parallel()
	fx := borgtest.New(t)
	ts := time.Date(2024, 11, 20, 12, 0, 0, 0, time.UTC)
	fx.Archive("a", ts, map[string]string{"keep/x.txt": "x", "secret/key.txt": "k", "secret/deep/k2": "k2", "secretary/y": "y"})
	fx.Archive("b", ts.Add(time.Hour), map[string]string{"keep/x.txt": "x"})
	c := clientFor(t, fx, nil)
	ctx := context.Background()
	before, err := c.ListArchives(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var idBefore string
	for _, a := range before.Archives {
		if a.Name == "a" {
			idBefore = a.ID
		}
	}
	if err := c.Recreate(ctx, "a", []string{"/secret"}); err != nil {
		t.Fatal(err)
	}
	got := walk(t, c, "a", "")
	for _, gone := range []string{"secret/key.txt", "secret/deep/k2"} {
		if _, ok := got[gone]; ok {
			t.Errorf("%s survived the purge", gone)
		}
	}
	for _, kept := range []string{"keep/x.txt", "secretary/y"} {
		if _, ok := got[kept]; !ok {
			t.Errorf("%s was removed but only secret/ was targeted", kept)
		}
	}
	after, _ := c.ListArchives(ctx)
	for _, a := range after.Archives {
		if a.Name == "a" && (a.ID == idBefore || !a.Time.Equal(ts)) {
			t.Errorf("rewritten snapshot: id changed=%v time=%v", a.ID != idBefore, a.Time)
		}
	}
	if len(after.Archives) != 2 {
		t.Errorf("snapshots: %d", len(after.Archives))
	}
}

func TestRecreateRejectsBadInput(t *testing.T) {
	c, err := NewClient(Config{Repo: "/r", Bin: "borg"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		paths []string
	}{{"", []string{"x"}}, {"a/b", []string{"x"}}, {"a", nil}, {"a", []string{""}}, {"a", []string{"."}}, {"a", []string{"x\ny"}}, {"a", []string{"x\x00"}}} {
		if err := c.Recreate(ctx, tc.name, tc.paths); err == nil {
			t.Errorf("%q %q must be rejected", tc.name, tc.paths)
		}
	}
}
