// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/borgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	borgtest.Cleanup()
	os.Exit(code)
}

// fakeSource replays canned entries per archive and honors the path-prefix contract.
type fakeSource struct {
	listing adapter.Listing
	err     error
	entries map[string][]adapter.Entry
	walked  atomic.Int64 // entries delivered, to prove early stop
}

func (f *fakeSource) ListArchives(context.Context) (adapter.Listing, error) { return f.listing, f.err }

func (f *fakeSource) Extract(_ context.Context, archive, p string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("content of " + archive + ":" + p)), nil
}

func (f *fakeSource) WalkEntries(_ context.Context, archive, prefix string, fn func(adapter.Entry) error) error {
	if f.err != nil {
		return f.err
	}
	for _, e := range f.entries[archive] {
		if prefix != "" && e.Path != prefix && !strings.HasPrefix(e.Path, prefix+"/") {
			continue
		}
		f.walked.Add(1)
		if err := fn(e); err != nil {
			return err
		}
	}
	return nil
}

func file(p string, size int64) adapter.Entry {
	return adapter.Entry{Path: p, Type: adapter.NodeFile, Size: size, MTime: time.Unix(1, 0).UTC()}
}
func dir(p string) adapter.Entry { return adapter.Entry{Path: p, Type: adapter.NodeDir} }

func TestNormalizePath(t *testing.T) {
	for in, want := range map[string]string{"": "", "/": "", ".": "", "/a//b/./c/": "a/b/c", "a b/it's\n": "a b/it's\n"} {
		if got, err := NormalizePath(in); err != nil || got != want {
			t.Errorf("%q -> %q %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"a/../b", "..", "a\x00b"} {
		if _, err := NormalizePath(in); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestSnapshotsNewestFirst(t *testing.T) {
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	src := &fakeSource{listing: adapter.Listing{Repo: adapter.RepoInfo{ID: "rid", Location: "repo", Encryption: "none"}, Archives: []adapter.ArchiveInfo{
		{Name: "old", ID: "1", Time: t0}, {Name: "b", ID: "3", Time: t0.Add(time.Hour)},
		{Name: "a", ID: "2", Time: t0.Add(time.Hour)}, {Name: "new", ID: "4", Time: t0.Add(2 * time.Hour)},
	}}}
	d := NewDirect(src, slog.Default())
	got, err := d.Snapshots(context.Background())
	var names []string
	for _, s := range got {
		names = append(names, s.Name)
	}
	if err != nil || strings.Join(names, ",") != "new,b,a,old" {
		t.Fatalf("%v %v", names, err)
	}
	r, err := d.Repository(context.Background())
	if err != nil || r.ID != "rid" || r.Encryption != "none" {
		t.Fatalf("%+v %v", r, err)
	}
	boom := errors.New("boom")
	if _, err := NewDirect(&fakeSource{err: boom}, nil).Snapshots(context.Background()); !errors.Is(err, boom) {
		t.Fatal("source error swallowed")
	}
	if _, err := NewDirect(&fakeSource{err: boom}, nil).Repository(context.Background()); !errors.Is(err, boom) {
		t.Fatal("source error swallowed")
	}
}

func tree() *fakeSource {
	return &fakeSource{entries: map[string][]adapter.Entry{"s": {
		dir(""), dir("docs"), file("docs/a.txt", 1), file("docs/b c.txt", 2),
		dir("docs/sub"), file("docs/sub/deep.txt", 3),
		{Path: "docs/ln", Type: adapter.NodeSymlink, LinkTarget: "a.txt"},
		file("implied/x/y.txt", 4), // no records for implied or implied/x
		file("lone.txt", 5),
	}}}
}

func TestResolve(t *testing.T) {
	ctx := context.Background()
	src := tree()
	d := NewDirect(src, nil)
	for p, want := range map[string]struct {
		kind     Kind
		name     string
		implicit bool
	}{
		"docs/a.txt": {KindFile, "a.txt", false}, "docs": {KindDir, "docs", false}, "/docs/sub/": {KindDir, "sub", false},
		"docs/ln": {KindSymlink, "ln", false}, "": {KindDir, "", false},
		"implied": {KindDir, "implied", true}, "implied/x": {KindDir, "x", true},
	} {
		n, err := d.Resolve(ctx, "s", p)
		if err != nil || n.Kind != want.kind || n.Name != want.name || n.Implicit != want.implicit {
			t.Errorf("%q: %+v %v", p, n, err)
		}
	}
	if n, _ := d.Resolve(ctx, "s", "docs/ln"); n.LinkTarget != "a.txt" {
		t.Errorf("link target lost: %+v", n)
	}
	if n, _ := d.Resolve(ctx, "s", "docs/a.txt"); n.Size != 1 || n.Path != "docs/a.txt" {
		t.Errorf("node %+v", n)
	}
	// Early stop: an exact match must not walk the rest of the subtree.
	src.walked.Store(0)
	if _, err := d.Resolve(ctx, "s", "docs"); err != nil || src.walked.Load() != 1 {
		t.Errorf("walked %d entries for a directory lookup (err %v)", src.walked.Load(), err)
	}
	_, err := d.Resolve(ctx, "s", "docs/missing")
	var pe *PathError
	if !errors.Is(err, ErrPathNotFound) || !errors.As(err, &pe) || pe.Snapshot != "s" || !strings.Contains(err.Error(), "docs/missing") {
		t.Errorf("missing: %v", err)
	}
	if _, err := d.Resolve(ctx, "s", "docs/../x"); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("dotdot: %v", err)
	}
	if n, err := NewDirect(&fakeSource{entries: map[string][]adapter.Entry{"s": nil}}, nil).Resolve(ctx, "s", ""); err != nil || !n.Implicit {
		t.Errorf("empty root: %+v %v", n, err)
	}
	boom := errors.New("boom")
	if _, err := NewDirect(&fakeSource{err: boom}, nil).Resolve(ctx, "s", "a"); !errors.Is(err, boom) {
		t.Errorf("source error: %v", err)
	}
}

func names(ns []Node) string {
	var s []string
	for _, n := range ns {
		s = append(s, n.Name)
	}
	return strings.Join(s, ",")
}

func TestChildren(t *testing.T) {
	ctx := context.Background()
	d := NewDirect(tree(), nil)
	for p, want := range map[string]string{
		"": "docs,implied,lone.txt", "docs": "a.txt,b c.txt,ln,sub", "docs/sub": "deep.txt", "implied": "x", "implied/x": "y.txt",
	} {
		got, err := d.Children(ctx, "s", p)
		if err != nil || names(got) != want {
			t.Errorf("%q: %q %v, want %q", p, names(got), err, want)
		}
	}
	kids, _ := d.Children(ctx, "s", "")
	for _, k := range kids {
		if k.Name == "implied" && !k.Implicit {
			t.Error("implied dir not flagged")
		}
		if k.Name == "docs" && k.Implicit {
			t.Error("recorded dir flagged implicit")
		}
	}
	late := &fakeSource{entries: map[string][]adapter.Entry{"s": {file("d/f", 1), dir("d")}}}
	if got, _ := NewDirect(late, nil).Children(ctx, "s", ""); len(got) != 1 || got[0].Implicit {
		t.Errorf("late explicit record lost: %+v", got)
	}
	if _, err := d.Children(ctx, "s", "docs/a.txt"); !errors.Is(err, ErrNotDir) {
		t.Errorf("file: %v", err)
	}
	if _, err := d.Children(ctx, "s", "nope"); !errors.Is(err, ErrPathNotFound) {
		t.Errorf("missing: %v", err)
	}
	if _, err := d.Children(ctx, "s", "a/../b"); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("invalid: %v", err)
	}
	if got, err := NewDirect(&fakeSource{entries: map[string][]adapter.Entry{"s": nil}}, nil).Children(ctx, "s", ""); err != nil || len(got) != 0 {
		t.Errorf("empty archive root: %v %v", got, err)
	}
	boom := errors.New("boom")
	if _, err := NewDirect(&fakeSource{err: boom}, nil).Children(ctx, "s", ""); !errors.Is(err, boom) {
		t.Errorf("source error: %v", err)
	}
}

func TestOpen(t *testing.T) {
	ctx := context.Background()
	d := NewDirect(tree(), nil)
	rc, err := d.Open(ctx, "s", "/docs/a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(rc); string(b) != "content of s:docs/a.txt" {
		t.Errorf("%q", b)
	}
	for p, want := range map[string]error{"docs": ErrNotFile, "docs/ln": ErrNotFile, "implied": ErrNotFile, "nope": ErrPathNotFound, "a/../b": ErrInvalidPath} {
		if _, err := d.Open(ctx, "s", p); !errors.Is(err, want) {
			t.Errorf("%q: %v want %v", p, err, want)
		}
	}
}

// Real borg through the real adapter, including hostile file names.
func TestIntegrationDirectOverRealRepository(t *testing.T) {
	t.Parallel()
	fx := borgtest.Shared(t)
	cl, err := adapter.NewClient(adapter.Config{Bin: fx.Bin, Repo: fx.Repo, Env: fx.Env})
	if err != nil {
		t.Fatal(err)
	}
	d := NewDirect(cl, nil)
	ctx := context.Background()
	snaps, err := d.Snapshots(ctx)
	if err != nil || len(snaps) != 2 || snaps[0].Name != "snap-2" || snaps[1].Name != "snap-1" {
		t.Fatalf("%+v %v", snaps, err)
	}
	kids, err := d.Children(ctx, "snap-1", "docs")
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, k := range kids {
		have[k.Name] = true
	}
	for _, n := range []string{"with space.txt", "quote'single.txt", "dollar$HOME.txt", "back`tick`.txt", "new\nline.txt", "re:literal.txt", "old-only.txt", "readme.txt"} {
		if !have[n] {
			t.Errorf("%q missing from %v", n, kids)
		}
	}
	n, err := d.Resolve(ctx, "snap-1", "pat[a]*/x?.txt")
	if err != nil || n.Kind != KindFile || n.Size != int64(len("glob chars")) {
		t.Errorf("glob-named file: %+v %v", n, err)
	}
	if _, err := d.Resolve(ctx, "snap-2", "docs/old-only.txt"); !errors.Is(err, ErrPathNotFound) {
		t.Errorf("file removed in snap-2: %v", err)
	}
	rc, err := d.Open(ctx, "snap-1", "docs/with space.txt")
	if err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(rc); err != nil || string(b) != "space" {
		t.Errorf("content %q %v", b, err)
	}
	if _, err := d.Open(ctx, "snap-2", "docs/old-only.txt"); !errors.Is(err, ErrPathNotFound) {
		t.Errorf("open removed file: %v", err)
	}
	if _, err := d.Children(ctx, "no-such-snap", ""); !errors.Is(err, adapter.KindNotFound) {
		t.Errorf("missing snapshot: %v", err)
	}
}

func TestImplicitRootHasEmptyName(t *testing.T) {
	src := &fakeSource{entries: map[string][]adapter.Entry{"s1": {file("a", 1)}}}
	n, err := NewDirect(src, nil).Resolve(context.Background(), "s1", "")
	if err != nil || n.Name != "" || n.Path != "" || n.Kind != KindDir || !n.Implicit {
		t.Fatalf("root = %+v, %v", n, err)
	}
}
