// SPDX-License-Identifier: AGPL-3.0-or-later

package index

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/core"
)

type fake struct {
	repoID   string
	archives []adapter.ArchiveInfo
	entries  map[string][]adapter.Entry
	failAt   int // fail the walk after this many entries (0: never)
	walks    atomic.Int64
}

func (f *fake) ListArchives(context.Context) (adapter.Listing, error) {
	return adapter.Listing{Repo: adapter.RepoInfo{ID: f.repoID}, Archives: f.archives}, nil
}
func (f *fake) Extract(_ context.Context, a, p string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(a + ":" + p)), nil
}
func (f *fake) WalkEntries(_ context.Context, a, prefix string, fn func(adapter.Entry) error) error {
	f.walks.Add(1)
	for i, e := range f.entries[a] {
		if f.failAt > 0 && i >= f.failAt {
			return errors.New("boom")
		}
		if prefix != "" && e.Path != prefix && !strings.HasPrefix(e.Path, prefix+"/") {
			continue
		}
		if err := fn(e); err != nil {
			return err
		}
	}
	return nil
}

func ts(n int64) time.Time { return time.Unix(1_700_000_000+n, 0).UTC() }
func fe(p string, size, mt int64) adapter.Entry {
	return adapter.Entry{Path: p, Type: adapter.NodeFile, Size: size, MTime: ts(mt), Mode: "-rw-r--r--", User: "u", Group: "g"}
}
func de(p string) adapter.Entry {
	return adapter.Entry{Path: p, Type: adapter.NodeDir, Mode: "drwxr-xr-x"}
}

func newFake() *fake {
	return &fake{
		repoID: "repo-1",
		archives: []adapter.ArchiveInfo{
			{Name: "job-a", ID: "id1", Time: ts(10)},
			{Name: "job-b", ID: "id2", Time: ts(20)},
			{Name: "other-c", ID: "id3", Time: ts(30)},
		},
		entries: map[string][]adapter.Entry{
			"job-a": {de("docs"), fe("docs/report.txt", 10, 1), fe("docs/old.txt", 5, 1), fe("top.txt", 1, 1)},
			// docs has no own record in job-b (implicit); report.txt changed; old.txt vanished.
			"job-b":   {fe("docs/report.txt", 11, 2), fe("docs/sub/deep/Report-final.txt", 3, 2), fe("top.txt", 1, 1)},
			"other-c": {de("docs"), fe("docs/report.txt", 11, 2), fe("top.txt", 1, 1)},
		},
	}
}

func openStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "idx.sqlite"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func snaps(f *fake) []core.Snapshot {
	s, _ := core.NewDirect(f, nil).Snapshots(context.Background())
	return s
}

func indexAll(t *testing.T, s *Store, f *fake) {
	t.Helper()
	if _, err := s.Bind(context.Background(), f.repoID); err != nil {
		t.Fatal(err)
	}
	for _, sn := range snaps(f) {
		if _, err := s.IndexSnapshot(context.Background(), f, sn); err != nil {
			t.Fatal(err)
		}
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// The indexed core must answer exactly like the direct one (plan 4.3).
func TestIndexedMatchesDirect(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openStore(t)
	indexAll(t, s, f)
	direct := core.NewDirect(f, nil)
	ifs := NewFS(s, direct, nil)
	if _, err := ifs.Snapshots(ctx); err != nil {
		t.Fatal(err)
	}
	for _, sn := range []string{"job-a", "job-b", "other-c"} {
		for _, p := range []string{"", "docs", "docs/sub", "docs/sub/deep", "docs/report.txt", "top.txt", "nope", "top.txt/x"} {
			wn, werr := direct.Resolve(ctx, sn, p)
			gn, gerr := ifs.Resolve(ctx, sn, p)
			if !reflect.DeepEqual(wn, gn) || errString(werr) != errString(gerr) {
				t.Errorf("Resolve(%s,%q): direct %+v %v, indexed %+v %v", sn, p, wn, werr, gn, gerr)
			}
			wc, werr := direct.Children(ctx, sn, p)
			gc, gerr := ifs.Children(ctx, sn, p)
			if !reflect.DeepEqual(wc, gc) || errString(werr) != errString(gerr) {
				t.Errorf("Children(%s,%q): direct %+v %v, indexed %+v %v", sn, p, wc, werr, gc, gerr)
			}
			for depth := 1; depth <= 3; depth++ {
				wt, werr := direct.Subtree(ctx, sn, p, depth)
				gt, gerr := ifs.Subtree(ctx, sn, p, depth)
				if !reflect.DeepEqual(wt, gt) || errString(werr) != errString(gerr) {
					t.Errorf("Subtree(%s,%q,%d): direct %+v %v, indexed %+v %v", sn, p, depth, wt, werr, gt, gerr)
				}
			}
		}
	}
	for _, limit := range []int{0, 2} {
		wv, _ := direct.Versions(ctx, "docs/report.txt", limit)
		gv, err := ifs.Versions(ctx, "docs/report.txt", limit)
		if err != nil || !reflect.DeepEqual(wv, gv) {
			t.Errorf("Versions limit %d: direct %+v, indexed %+v (%v)", limit, wv, gv, err)
		}
	}
	if len(ifs.Pending()) != 0 {
		t.Errorf("nothing should be pending: %v", ifs.Pending())
	}
	rc, err := ifs.Open(ctx, "job-b", "top.txt")
	if err != nil {
		t.Fatal(err)
	}
	_ = rc.Close()
	if _, err := ifs.Open(ctx, "job-b", "docs"); !errors.Is(err, core.ErrNotFile) {
		t.Errorf("open dir: %v", err)
	}
	if _, err := ifs.Open(ctx, "job-b", "nope"); !errors.Is(err, core.ErrPathNotFound) {
		t.Errorf("open missing: %v", err)
	}
}

func TestFallThroughSchedulesIndexing(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openStore(t)
	ifs := NewFS(s, core.NewDirect(f, nil), nil)
	if _, err := ifs.Snapshots(ctx); err != nil {
		t.Fatal(err)
	}
	n, err := ifs.Children(ctx, "job-b", "docs")
	if err != nil || len(n) != 2 {
		t.Fatalf("answer must come from the repository: %v %v", n, err)
	}
	p := ifs.Pending()
	if len(p) != 1 || p[0].Name != "job-b" {
		t.Fatalf("pending = %v", p)
	}
	// Indexing is never required: Open and Versions also work unindexed.
	rc, err := ifs.Open(ctx, "job-b", "top.txt")
	if err != nil {
		t.Fatal(err)
	}
	_ = rc.Close()
	if v, err := ifs.Versions(ctx, "top.txt", 0); err != nil || len(v.Versions) != 3 {
		t.Fatalf("versions: %+v %v", v, err)
	}
	if got := len(ifs.Pending()); got != 3 {
		t.Fatalf("all examined snapshots pending, got %d", got)
	}
}

func TestInterruptedIndexingRollsBack(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openStore(t)
	if _, err := s.Bind(ctx, f.repoID); err != nil {
		t.Fatal(err)
	}
	f.failAt = 2
	sn := snaps(f)[1]
	if _, err := s.IndexSnapshot(ctx, f, sn); err == nil {
		t.Fatal("want error")
	}
	if s.Complete(ctx, sn.Name) {
		t.Fatal("partial snapshot reported complete")
	}
	var versions, paths, snapsN int
	_ = s.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM versions),(SELECT count(*) FROM paths),(SELECT count(*) FROM snapshots)`).Scan(&versions, &paths, &snapsN)
	if versions+paths+snapsN != 0 {
		t.Fatalf("leftovers after rollback: versions=%d paths=%d snapshots=%d", versions, paths, snapsN)
	}
	// Cancellation is the same.
	f.failAt = 0
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.IndexSnapshot(cctx, f, sn); err == nil || s.Complete(ctx, sn.Name) {
		t.Fatalf("cancelled indexing must fail and leave nothing: %v", err)
	}
	if _, err := s.IndexSnapshot(ctx, f, sn); err != nil || !s.Complete(ctx, sn.Name) {
		t.Fatalf("retry: %v", err)
	}
}

func TestLeftoverIncompleteRowsDroppedOnOpen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "i.sqlite")
	s, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.Bind(ctx, "r")
	if _, err := s.db.ExecContext(ctx, `INSERT INTO snapshots(name,archive_id,time,status,indexed_at) VALUES('x','i',1,'indexing',1)`); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s, err = Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	var n int
	_ = s.db.QueryRowContext(context.Background(), `SELECT count(*) FROM snapshots`).Scan(&n)
	if n != 0 {
		t.Fatal("incomplete snapshot survived reopen")
	}
}

func TestFingerprintMismatchRebuilds(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openStore(t)
	indexAll(t, s, f)
	if !s.Complete(ctx, "job-a") {
		t.Fatal("precondition")
	}
	if rebuilt, err := s.Bind(ctx, "repo-1"); err != nil || rebuilt {
		t.Fatalf("same repo: %v %v", rebuilt, err)
	}
	if rebuilt, err := s.Bind(ctx, "repo-2"); err != nil || !rebuilt {
		t.Fatalf("other repo must rebuild: %v %v", rebuilt, err)
	}
	if s.Complete(ctx, "job-a") {
		t.Fatal("old data survived a fingerprint change")
	}
	if _, err := s.Bind(ctx, ""); err == nil {
		t.Fatal("empty fingerprint accepted")
	}
}

func TestCorruptSQLiteFileIsDiscarded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "i.sqlite")
	if err := os.WriteFile(path, append([]byte(sqliteMagic), []byte("then garbage, not a valid page at all")...), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path, nil)
	if err != nil {
		t.Fatalf("a corrupt index is disposable: %v", err)
	}
	_ = s.Close()
}

// A file that is not an index (a typo in the configured path) is never deleted.
func TestForeignFileIsNeverDeleted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.txt")
	body := []byte("my precious notes, not a database, long enough to look like a page")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(path, nil); err == nil {
		_ = s.Close()
		t.Fatal("a foreign file must be refused")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != string(body) {
		t.Fatalf("foreign file changed: %q %v", got, err)
	}
}

func TestIndexFilesAreOwnerOnly(t *testing.T) {
	old := syscall.Umask(0o022)
	defer syscall.Umask(old)
	path := filepath.Join(t.TempDir(), "d", "i.sqlite")
	s, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if st, err := os.Stat(path + suffix); err == nil && st.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has mode %v", path+suffix, st.Mode().Perm())
		}
	}
}

func TestDSNEscapesThePath(t *testing.T) {
	s := &Store{path: "/tmp/a?b#c%d/i.sqlite"}
	d := s.dsn(false)
	if strings.Contains(strings.SplitN(d, "?_pragma", 2)[0], "?") || strings.Contains(strings.SplitN(d, "?_pragma", 2)[0], "#") {
		t.Fatalf("path not escaped: %s", d)
	}
	path := filepath.Join(t.TempDir(), "a?b#c%d.sqlite")
	st, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the database must be at the exact path: %v", err)
	}
}

func TestSyncRemovesVanishedAndInvalidatesRewritten(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openStore(t)
	indexAll(t, s, f)
	repo := snaps(f)
	if d, _ := s.Drift(ctx, repo); !d.Clean() {
		t.Fatalf("fresh index must be clean: %+v", d)
	}
	// job-a is deleted; other-c is rewritten (new archive id).
	var remaining []core.Snapshot
	for _, sn := range repo {
		switch sn.Name {
		case "job-a":
			continue
		case "other-c":
			sn.ID = "new-id"
		}
		remaining = append(remaining, sn)
	}
	d, err := s.Drift(ctx, remaining)
	if err != nil || !reflect.DeepEqual(d.Vanished, []string{"job-a"}) || !reflect.DeepEqual(d.Rewritten, []string{"other-c"}) || len(d.Unindexed) != 1 {
		t.Fatalf("drift = %+v %v", d, err)
	}
	if !s.Complete(ctx, "job-a") {
		t.Fatal("Drift must be read-only")
	}
	if _, err := s.Sync(ctx, remaining); err != nil {
		t.Fatal(err)
	}
	if s.Complete(ctx, "job-a") || s.Complete(ctx, "other-c") || !s.Complete(ctx, "job-b") {
		t.Fatal("sync outcome wrong")
	}
	// Paths used only by the vanished snapshot are gone.
	var n int
	_ = s.db.QueryRowContext(ctx, `SELECT count(*) FROM paths WHERE path='docs/old.txt'`).Scan(&n)
	if n != 0 {
		t.Fatal("orphan path kept")
	}
	// Re-indexing the rewritten snapshot makes it complete again.
	f.archives = []adapter.ArchiveInfo{{Name: "job-b", ID: "id2", Time: ts(20)}, {Name: "other-c", ID: "new-id", Time: ts(30)}}
	for _, sn := range remaining {
		if _, err := s.IndexSnapshot(ctx, f, sn); err != nil {
			t.Fatal(err)
		}
	}
	if d, _ := s.Drift(ctx, remaining); !d.Clean() {
		t.Fatalf("after reindex: %+v", d)
	}
}

func TestFSSyncOnSnapshots(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openStore(t)
	indexAll(t, s, f)
	ifs := NewFS(s, core.NewDirect(f, nil), nil)
	f.archives = f.archives[1:] // job-a deleted in the repository
	if _, err := ifs.Snapshots(ctx); err != nil {
		t.Fatal(err)
	}
	if s.Complete(ctx, "job-a") {
		t.Fatal("versions of a vanished snapshot must be removed automatically")
	}
}

func TestFSRebindsOnOtherRepository(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openStore(t)
	indexAll(t, s, f)
	f.repoID = "repo-2"
	ifs := NewFS(s, core.NewDirect(f, nil), nil)
	if _, err := ifs.Snapshots(ctx); err != nil {
		t.Fatal(err)
	}
	if s.Complete(ctx, "job-b") {
		t.Fatal("index of another repository must not serve")
	}
}

func TestIndexSnapshotSkipsWhenAlreadyComplete(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openStore(t)
	indexAll(t, s, f)
	before := f.walks.Load()
	n, err := s.IndexSnapshot(ctx, f, snaps(f)[0])
	if err != nil || n != 0 || f.walks.Load() != before {
		t.Fatalf("re-index of complete snapshot must be a no-op: %d %v", n, err)
	}
}

func ptr(n int64) *int64 { return &n }

func hitPaths(r SearchResult) []string {
	var out []string
	for _, h := range r.Hits {
		out = append(out, h.Path)
	}
	return out
}

func TestSearch(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openStore(t)
	indexAll(t, s, f)
	repo := snaps(f)
	run := func(q Query) SearchResult {
		t.Helper()
		r, err := s.Search(ctx, q, repo)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	eq := func(name string, q Query, want ...string) {
		t.Helper()
		got := hitPaths(run(q))
		if len(got) == 0 && len(want) == 0 {
			return
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}
	eq("substring ranked", Query{Text: "report"}, "docs/report.txt", "docs/sub/deep/Report-final.txt")
	eq("exact", Query{Text: "report.txt"}, "docs/report.txt")
	eq("directories included", Query{Text: "sub"}, "docs/sub")
	eq("glob basename", Query{Text: "*.txt"}, "top.txt", "docs/old.txt", "docs/report.txt", "docs/sub/deep/Report-final.txt")
	eq("glob path", Query{Text: "docs/*/report-*", PathMode: true}, "docs/sub/deep/Report-final.txt")
	eq("path mode", Query{Text: "docs/sub", PathMode: true}, "docs/sub", "docs/sub/deep", "docs/sub/deep/Report-final.txt")
	eq("? and []", Query{Text: "re?ort.tx[t]"}, "docs/report.txt")
	eq("like metacharacters are literal", Query{Text: "100%_"})
	eq("deleted", Query{Text: "old", DeletedOnly: true}, "docs/old.txt")
	eq("deleted vs newest", Query{Text: "report", DeletedOnly: true}, "docs/sub/deep/Report-final.txt")
	eq("latest only", Query{Text: "old", LatestOnly: true})
	eq("latest only keeps current", Query{Text: "top", LatestOnly: true}, "top.txt")
	eq("job prefix", Query{Text: "report", Job: "job"}, "docs/report.txt", "docs/sub/deep/Report-final.txt")
	eq("job other", Query{Text: "report", Job: "other"}, "docs/report.txt")
	eq("size", Query{Text: "report", MinSize: 11, MaxSize: ptr(11)}, "docs/report.txt")
	eq("after", Query{Text: "txt", After: ts(2)}, "docs/report.txt", "docs/sub/deep/Report-final.txt")
	eq("before", Query{Text: "txt", Before: ts(1)}, "top.txt", "docs/old.txt", "docs/report.txt")

	// Collapsing: report.txt is in 3 snapshots with 2 distinct versions.
	h := run(Query{Text: "report.txt", Expand: true}).Hits[0]
	if h.Snapshots != 3 || h.Versions != 2 || len(h.Occurrences) != 3 || h.Newest.Name != "other-c" || h.Oldest.Name != "job-a" || h.Deleted {
		t.Fatalf("hit = %+v", h)
	}
	if h := run(Query{Text: "report.txt"}).Hits[0]; h.Occurrences != nil {
		t.Fatal("occurrences only when expanded")
	}
	r := run(Query{Text: "txt", Limit: 1})
	if len(r.Hits) != 1 || !r.Truncated {
		t.Fatalf("limit: %+v", r)
	}
	// Trimming to the limit keeps the best-ranked paths, not arbitrary ones.
	full := hitPaths(run(Query{Text: "txt", Limit: 100}))
	for n := 1; n < len(full); n++ {
		r := run(Query{Text: "txt", Limit: n})
		if !reflect.DeepEqual(hitPaths(r), full[:n]) || !r.Truncated {
			t.Fatalf("limit %d: %v, want prefix of %v", n, hitPaths(r), full)
		}
	}
	if _, err := s.Search(ctx, Query{}, repo); err == nil {
		t.Fatal("empty query accepted")
	}
	// Repeated searches on the same store work (temp table lifecycle).
	_ = run(Query{Text: "txt"})
}

func TestSearchReportsUnindexed(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openStore(t)
	_, _ = s.Bind(ctx, f.repoID)
	repo := snaps(f)
	if _, err := s.IndexSnapshot(ctx, f, repo[len(repo)-1]); err != nil { // job-a, the oldest
		t.Fatal(err)
	}
	r, err := s.Search(ctx, Query{Text: "report"}, repo)
	if err != nil {
		t.Fatal(err)
	}
	if r.Indexed != 1 || r.Total != 3 || len(r.Unindexed) != 2 {
		t.Fatalf("coverage = %+v", r)
	}
	if len(r.Hits) != 1 || r.Hits[0].Snapshots != 1 {
		t.Fatalf("hits = %+v", r.Hits)
	}
}

func TestHistory(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openStore(t)
	indexAll(t, s, f)
	repo := snaps(f)
	h, err := s.History(ctx, "docs/old.txt", repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Entries) != 2 || h.Entries[0].Change != core.Removed || h.Entries[0].Snapshot.Name != "job-b" ||
		h.Entries[1].Change != core.Added || h.Entries[1].Snapshot.Name != "job-a" {
		t.Fatalf("old.txt: %+v", h.Entries)
	}
	h, _ = s.History(ctx, "docs/report.txt", repo)
	var got []string
	for _, e := range h.Entries {
		got = append(got, e.Snapshot.Name+":"+string(e.Change)+map[bool]string{true: "=", false: ""}[e.Unchanged])
	}
	if !reflect.DeepEqual(got, []string{"other-c:=", "job-b:modified", "job-a:added"}) {
		t.Fatalf("report: %v", got)
	}
	// Re-added after removal.
	f.entries["other-c"] = append(f.entries["other-c"], fe("docs/old.txt", 5, 1))
	f.archives[2].ID = "id3b"
	repo = snaps(f)
	_, _ = s.Sync(ctx, repo)
	if _, err := s.IndexSnapshot(ctx, f, repo[0]); err != nil {
		t.Fatal(err)
	}
	h, _ = s.History(ctx, "docs/old.txt", repo)
	if len(h.Entries) != 3 || h.Entries[0].Change != core.Added || h.Entries[1].Change != core.Removed {
		t.Fatalf("readded: %+v", h.Entries)
	}
	// Unindexed snapshots are reported, not guessed.
	_, _ = s.Sync(ctx, repo[1:])
	h, _ = s.History(ctx, "top.txt", repo)
	if len(h.Unindexed) != 1 {
		t.Fatalf("unindexed: %+v", h)
	}
	h, _ = s.History(ctx, "never.txt", repo)
	if len(h.Entries) != 0 {
		t.Fatalf("never existed: %+v", h)
	}
}

func TestRebuildKeepsBinding(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openStore(t)
	indexAll(t, s, f)
	if err := s.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	if s.Complete(ctx, "job-a") {
		t.Fatal("rebuild must empty the index")
	}
	if rebuilt, _ := s.Bind(ctx, f.repoID); rebuilt {
		t.Fatal("binding must survive a rebuild")
	}
}

func TestManyFiles(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	var es []adapter.Entry
	for d := 0; d < 3; d++ {
		dn := "d" + string(rune('a'+d))
		es = append(es, de(dn))
		for i := 0; i < 300; i++ {
			es = append(es, fe(dn+"/f"+strconv.Itoa(i), int64(i), 1))
		}
	}
	f.entries["job-a"] = es
	s := openStore(t)
	_, _ = s.Bind(ctx, f.repoID)
	n, err := s.IndexSnapshot(ctx, f, snaps(f)[2])
	if err != nil || n != int64(len(es)) {
		t.Fatalf("indexed %d of %d: %v", n, len(es), err)
	}
	kids, err := s.Children(ctx, "job-a", "dc")
	if err != nil || len(kids) != 300 {
		t.Fatalf("children: %d %v", len(kids), err)
	}
}

func TestDiscardRemovesTheFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "i.sqlite")
	s, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Discard(); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if _, err := os.Stat(path + suffix); err == nil {
			t.Errorf("%s survived", path+suffix)
		}
	}
}

// A valid SQLite database that is not ours (a mistyped index path) is never altered.
func TestForeignSQLiteDatabaseIsNeverModified(t *testing.T) {
	path := filepath.Join(t.TempDir(), "other.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(context.Background(), `CREATE TABLE paths(x); INSERT INTO paths VALUES('mine')`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if s, err := Open(path, nil); err == nil {
		_ = s.Close()
		t.Fatal("a foreign database must be refused")
	}
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var v string
	if err := db.QueryRowContext(context.Background(), `SELECT x FROM paths`).Scan(&v); err != nil || v != "mine" {
		t.Fatalf("foreign data changed: %q %v", v, err)
	}
	var n int
	if err := db.QueryRowContext(context.Background(), `SELECT count(*) FROM sqlite_master WHERE name IN ('meta','versions','snapshots')`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("strata tables were added to a foreign file: %d %v", n, err)
	}
}
