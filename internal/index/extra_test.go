// SPDX-License-Identifier: AGPL-3.0-or-later

package index

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/core"
)

func TestIndexMissingNewestFirstAndIdempotent(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openStore(t)
	_, _ = s.Bind(ctx, f.repoID)
	var order []string
	progress := func(sn core.Snapshot, i, n int) {
		if n != 3 || i != len(order)+1 {
			t.Errorf("progress %d/%d", i, n)
		}
		order = append(order, sn.Name)
	}
	if err := s.IndexMissing(ctx, f, snaps(f), progress); err != nil {
		t.Fatal(err)
	}
	if len(order) != 3 || order[0] != "other-c" || order[2] != "job-a" {
		t.Fatalf("order = %v", order)
	}
	order = nil
	if err := s.IndexMissing(ctx, f, snaps(f), progress); err != nil || len(order) != 0 {
		t.Fatalf("second run must do nothing: %v %v", err, order)
	}
	f.failAt = 1
	f.archives = append(f.archives, adapter.ArchiveInfo{Name: "new", ID: "n", Time: ts(40)})
	f.entries["new"] = []adapter.Entry{de("a"), fe("a/b", 1, 1)}
	if err := s.IndexMissing(ctx, f, snaps(f), nil); err == nil {
		t.Fatal("walk error must surface")
	}
	if s.Complete(ctx, "new") {
		t.Fatal("failed snapshot must not be complete")
	}
}

func TestSampleStratifiedAndReproducible(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	var es []adapter.Entry
	sizes := []int64{0, 0, 0, 10, 20, 30, 5000, 6000, 7000, 2 << 20, 3 << 20, 4 << 20, 100 << 20, 200 << 20}
	for i, sz := range sizes {
		es = append(es, fe("f"+strconv.Itoa(i), sz, 1))
	}
	link := fe("link", 0, 1)
	link.HardlinkOf = "f9"
	es = append(es, link, de("d"), adapter.Entry{Path: "sym", Type: adapter.NodeSymlink, LinkTarget: "f1"})
	f.entries["job-a"] = es
	s := openStore(t)
	_, _ = s.Bind(ctx, f.repoID)
	if _, err := s.Sample(ctx, "job-a", 2, 1); !errors.Is(err, ErrNotIndexed) {
		t.Fatalf("unindexed snapshot: %v", err)
	}
	if _, err := s.IndexSnapshot(ctx, f, snaps(f)[2]); err != nil {
		t.Fatal(err)
	}
	a, err := s.Sample(ctx, "job-a", 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	perClass := map[string]int{}
	for _, it := range a {
		perClass[it.Stratum]++
		if it.Node.Kind != core.KindFile || it.Node.HardlinkOf != "" {
			t.Errorf("only plain regular files: %+v", it.Node)
		}
	}
	for _, c := range []string{"empty", "small (<4 KiB)", "medium (<1 MiB)", "large (<64 MiB)", "huge (>=64 MiB)"} {
		if perClass[c] != 2 {
			t.Errorf("class %q has %d items, want 2 (all: %v)", c, perClass[c], perClass)
		}
	}
	b, _ := s.Sample(ctx, "job-a", 2, 1)
	if len(a) != len(b) {
		t.Fatal("not reproducible")
	}
	for i := range a {
		if a[i].Node.Path != b[i].Node.Path {
			t.Fatal("same seed must give the same sample")
		}
	}
	c, _ := s.Sample(ctx, "job-a", 1, 12345)
	if len(c) != 5 {
		t.Fatalf("one per class expected, got %d", len(c))
	}
}

func TestTryLockExclusive(t *testing.T) {
	s := openStore(t)
	unlock, ok := s.TryLock()
	if !ok {
		t.Fatal("first lock must succeed")
	}
	s2, err := Open(s.path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s2.Close() }()
	if _, ok := s2.TryLock(); ok {
		t.Fatal("second lock must fail while held")
	}
	unlock()
	u2, ok := s2.TryLock()
	if !ok {
		t.Fatal("lock must be free after unlock")
	}
	u2()
	bad := &Store{path: filepath.Join(t.TempDir(), "missing-dir", "x.sqlite")}
	if _, ok := bad.TryLock(); ok {
		t.Fatal("unwritable lock location must report not-acquired")
	}
}

func TestResolveEdgeCases(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openStore(t)
	indexAll(t, s, f)
	if _, err := s.Resolve(ctx, "job-a", "../x"); !errors.Is(err, core.ErrInvalidPath) {
		t.Errorf("traversal: %v", err)
	}
	if _, err := s.Resolve(ctx, "unknown", "x"); !errors.Is(err, ErrNotIndexed) {
		t.Errorf("unindexed: %v", err)
	}
	if _, err := s.Children(ctx, "job-a", "top.txt"); !errors.Is(err, core.ErrNotDir) {
		t.Errorf("children of file: %v", err)
	}
	if _, err := s.Children(ctx, "job-a", "a\x00b"); !errors.Is(err, core.ErrInvalidPath) {
		t.Errorf("nul: %v", err)
	}
	if _, err := s.Subtree(ctx, "job-a", "..", 1); !errors.Is(err, core.ErrInvalidPath) {
		t.Errorf("subtree: %v", err)
	}
	if _, err := s.Versions(ctx, "..", nil); !errors.Is(err, core.ErrInvalidPath) {
		t.Errorf("versions: %v", err)
	}
	old := core.MaxSubtreeNodes
	core.MaxSubtreeNodes = 1
	defer func() { core.MaxSubtreeNodes = old }()
	if _, err := s.Subtree(ctx, "job-a", "", 3); !errors.Is(err, core.ErrTooLarge) {
		t.Errorf("bound: %v", err)
	}
}

func TestGlobRegexpEdgeCases(t *testing.T) {
	for g, tc := range map[string]map[string]bool{
		"a[!b]c":  {"axc": true, "abc": false},
		"a[b":     {"a[b": true},
		"x.y*":    {"x.yz": true, "xqy": false},
		"[a-c]?":  {"bz": true, "dz": false},
		"(a|b)*+": {"(a|b)zz+": true},
	} {
		re, err := globRE(g)
		if err != nil {
			t.Fatalf("%q: %v", g, err)
		}
		for in, want := range tc {
			if re.MatchString(in) != want {
				t.Errorf("glob %q on %q = %v, want %v", g, in, !want, want)
			}
		}
	}
}

func TestFSFallsBackWhenStoreUnavailable(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openStore(t)
	ifs := NewFS(s, core.NewDirect(f, nil), nil)
	_ = s.Close() // a broken index must never break the core
	if _, err := ifs.Snapshots(ctx); err != nil {
		t.Fatalf("snapshots: %v", err)
	}
	if n, err := ifs.Children(ctx, "job-a", "docs"); err != nil || len(n) != 2 {
		t.Fatalf("children: %v %v", n, err)
	}
	if v, err := ifs.Versions(ctx, "top.txt", 0); err != nil || len(v.Versions) != 3 {
		t.Fatalf("versions: %+v %v", v, err)
	}
	if err := ifs.Ready(ctx); err != nil {
		t.Logf("ready: %v", err) // binding to a closed store fails; callers see the error
	}
}

// A long indexing transaction (the background indexer) must not stall or
// break other processes that only read, nor make Open wipe the index.
func TestReadersNotBlockedByLongWriteTransaction(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openStore(t)
	indexAll(t, s, f)
	tx, err := s.wdb.BeginTx(ctx, nil) // the "background indexer": holds the write lock
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta(k,v) VALUES('held','1')`); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	s2, err := Open(s.path, nil)
	if err != nil {
		t.Fatalf("open while a writer is active: %v", err)
	}
	defer func() { _ = s2.Close() }()
	if !s2.Complete(ctx, "job-a") {
		t.Fatal("a concurrent open must not wipe the index")
	}
	if _, err := s2.Search(ctx, Query{Text: "report"}, snaps(f)); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Children(ctx, "job-a", "docs"); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("readers waited %v for the writer", d)
	}
}

func TestConcurrentFirstBind(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "i.sqlite")
	a, _ := Open(path, nil)
	b, _ := Open(path, nil)
	defer func() { _ = a.Close(); _ = b.Close() }()
	errs := make(chan error, 2)
	for _, s := range []*Store{a, b} {
		go func() { _, err := s.Bind(ctx, "same"); errs <- err }()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent bind: %v", err)
		}
	}
}

func TestSizeFilterZeroMeansEmptyOnly(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	f.entries["other-c"] = append(f.entries["other-c"], fe("empty.txt", 0, 1))
	s := openStore(t)
	indexAll(t, s, f)
	r, err := s.Search(ctx, Query{Text: "txt", MaxSize: ptr(0)}, snaps(f))
	if err != nil || len(r.Hits) != 1 || r.Hits[0].Path != "empty.txt" {
		t.Fatalf("max-size 0: %+v %v", r.Hits, err)
	}
}

func TestSnapshotsDoesNotWaitForBusyIndex(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openStore(t)
	indexAll(t, s, f)
	ifs := NewFS(s, core.NewDirect(f, nil), nil)
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta(k,v) VALUES('held','1')`); err != nil {
		t.Fatal(err)
	}
	f.archives = f.archives[1:] // drift: Sync would need the write lock
	start := time.Now()
	if _, err := ifs.Snapshots(ctx); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > syncWait+time.Second {
		t.Fatalf("Snapshots waited %v", d)
	}
}

func TestIndexSnapshotReportsBusyWhenAnotherWriterHoldsTheLock(t *testing.T) {
	old := busyTimeoutMS
	busyTimeoutMS = 150
	defer func() { busyTimeoutMS = old }()
	ctx := context.Background()
	f := newFake()
	s := openStore(t)
	_, _ = s.Bind(ctx, f.repoID)
	tx, err := s.wdb.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO meta(k,v) VALUES('held','1')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.IndexSnapshot(ctx, f, snaps(f)[0]); !errors.Is(err, ErrBusy) {
		t.Fatalf("want ErrBusy, got %v", err)
	}
}

func TestResetDoesNotWipeAFreshSchema(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openStore(t)
	indexAll(t, s, f)
	if err := s.reset(ctx, "", true); err != nil {
		t.Fatal(err)
	}
	if !s.Complete(ctx, "job-a") {
		t.Fatal("a usable index must survive a conditional reset")
	}
}
