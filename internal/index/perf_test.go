// SPDX-License-Identifier: AGPL-3.0-or-later

package index

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/core"
)

// Performance targets of plan 15 for the index, asserted only when
// STRATA_PERF=1 (CI runs them in the perf job; building the fixture takes
// tens of seconds):
//
//	Search across 30 snapshots, indexed   < 200 ms
//	History of one path, indexed          <  50 ms
//
// STRATA_PERF_SLACK multiplies the budgets for slow shared runners.
const (
	perfSnapshots   = 30
	perfFilesPer    = 10_000
	perfSearchLimit = 200 * time.Millisecond
	perfHistLimit   = 50 * time.Millisecond
)

func perfSlack() float64 {
	if v, err := strconv.ParseFloat(os.Getenv("STRATA_PERF_SLACK"), 64); err == nil && v >= 1 {
		return v
	}
	return 1
}

func TestPerfSearchAndHistory(t *testing.T) {
	if os.Getenv("STRATA_PERF") != "1" {
		t.Skip("set STRATA_PERF=1 to run the index performance targets")
	}
	ctx := context.Background()
	f := &fake{repoID: "perf", entries: map[string][]adapter.Entry{}}
	var repo []core.Snapshot
	for i := 0; i < perfSnapshots; i++ {
		name := "snap-" + strconv.Itoa(i)
		f.archives = append(f.archives, adapter.ArchiveInfo{Name: name, ID: "id" + strconv.Itoa(i), Time: ts(int64(i))})
		var es []adapter.Entry
		for d := 0; d < 100; d++ {
			dn := "dir" + strconv.Itoa(d)
			es = append(es, de(dn))
			for j := 0; j < perfFilesPer/100; j++ {
				// Most files never change; a tenth change every snapshot.
				mt := int64(1)
				if j%10 == 0 {
					mt = int64(i)
				}
				es = append(es, fe(dn+"/file-"+strconv.Itoa(j)+".dat", int64(j), mt))
			}
		}
		f.entries[name] = es
		repo = append(repo, core.Snapshot{Name: name, ID: "id" + strconv.Itoa(i), Time: ts(int64(i))})
	}
	s, err := Open(filepath.Join(t.TempDir(), "perf.sqlite"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	_, _ = s.Bind(ctx, "perf")
	start := time.Now()
	for _, sn := range repo {
		if _, err := s.IndexSnapshot(ctx, f, sn); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("indexed %d snapshots x %d entries in %v", perfSnapshots, perfFilesPer+100, time.Since(start))

	slack := time.Duration(perfSlack())
	best := func(fn func() error) time.Duration {
		d := time.Hour
		for i := 0; i < 3; i++ { // best of three: the target is about the query, not scheduler noise
			t0 := time.Now()
			if err := fn(); err != nil {
				t.Fatal(err)
			}
			if e := time.Since(t0); e < d {
				d = e
			}
		}
		return d
	}
	for _, q := range []Query{{Text: "file-77"}, {Text: "file-7?.dat"}, {Text: "dir5/file", PathMode: true}} {
		d := best(func() error { _, err := s.Search(ctx, q, repo); return err })
		t.Logf("search %q: %v", q.Text, d)
		if d > perfSearchLimit*slack {
			t.Errorf("search %q took %v, budget %v", q.Text, d, perfSearchLimit*slack)
		}
	}
	d := best(func() error { _, err := s.History(ctx, "dir5/file-50.dat", repo); return err })
	t.Logf("history: %v", d)
	if d > perfHistLimit*slack {
		t.Errorf("history took %v, budget %v", d, perfHistLimit*slack)
	}
}
