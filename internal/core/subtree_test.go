// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/adapter"
)

func paths(ns []Node) string {
	var s []string
	for _, n := range ns {
		s = append(s, n.Path)
	}
	return strings.Join(s, ",")
}

func TestSubtreeDepthsAndOrdering(t *testing.T) {
	ctx := context.Background()
	src := &fakeSource{entries: map[string][]adapter.Entry{"s": {
		dir(""), dir("a"), file("a-b", 1), file("a/z.txt", 1), dir("a/sub"), file("a/sub/deep.txt", 2), file("a/sub/deeper/x/y.txt", 3),
		file("m/implied.txt", 4), file("top.txt", 5),
	}}}
	d := NewDirect(src, nil)
	for depth, want := range map[int]string{
		0: "a,a-b,m,top.txt", // depth below 1 behaves as 1
		1: "a,a-b,m,top.txt",
		2: "a,a/sub,a/z.txt,a-b,m,m/implied.txt,top.txt",
		3: "a,a/sub,a/sub/deep.txt,a/sub/deeper,a/z.txt,a-b,m,m/implied.txt,top.txt",
	} {
		got, err := d.Subtree(ctx, "s", "", depth)
		if err != nil || paths(got) != want {
			t.Errorf("depth %d: %s %v\nwant %s", depth, paths(got), err, want)
		}
	}
	got, err := d.Subtree(ctx, "s", "/a/", 2)
	if err != nil || paths(got) != "a/sub,a/sub/deep.txt,a/sub/deeper,a/z.txt" {
		t.Errorf("sub-path: %s %v", paths(got), err)
	}
	for _, n := range got {
		if n.Path == "a/sub/deeper" && !n.Implicit {
			t.Error("implied directory not flagged")
		}
	}
	if _, err := d.Subtree(ctx, "s", "a/z.txt", 1); !errors.Is(err, ErrNotDir) {
		t.Errorf("file: %v", err)
	}
	if _, err := d.Subtree(ctx, "s", "nope", 1); !errors.Is(err, ErrPathNotFound) {
		t.Errorf("missing: %v", err)
	}
	if _, err := d.Subtree(ctx, "s", "a/../b", 1); !errors.Is(err, ErrInvalidPath) {
		t.Errorf("invalid: %v", err)
	}
	boom := errors.New("boom")
	if _, err := NewDirect(&fakeSource{err: boom}, nil).Subtree(ctx, "s", "", 1); !errors.Is(err, boom) {
		t.Errorf("source error: %v", err)
	}
	if got, err := NewDirect(&fakeSource{entries: map[string][]adapter.Entry{"s": nil}}, nil).Subtree(ctx, "s", "", 2); err != nil || len(got) != 0 {
		t.Errorf("empty root: %v %v", got, err)
	}
}

func TestSubtreeBound(t *testing.T) {
	old := MaxSubtreeNodes
	MaxSubtreeNodes = 3
	defer func() { MaxSubtreeNodes = old }()
	src := &fakeSource{entries: map[string][]adapter.Entry{"s": {file("a", 1), file("b", 1), file("c", 1), file("d", 1)}}}
	if _, err := NewDirect(src, nil).Subtree(context.Background(), "s", "", 1); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("%v", err)
	}
}

// versionSource serves different trees per archive.
func versionSource() *fakeSource {
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	return &fakeSource{
		listing: adapter.Listing{Archives: []adapter.ArchiveInfo{
			{Name: "s1", ID: "1", Time: t0}, {Name: "s2", ID: "2", Time: t0.Add(time.Hour)},
			{Name: "s3", ID: "3", Time: t0.Add(2 * time.Hour)}, {Name: "s4", ID: "4", Time: t0.Add(3 * time.Hour)},
		}},
		entries: map[string][]adapter.Entry{
			"s1": {file("docs/a.txt", 1)},
			"s2": {file("docs/a.txt", 2)},
			"s3": {file("other.txt", 1)},
			"s4": {file("docs/a.txt", 4)},
		},
	}
}

func TestVersions(t *testing.T) {
	d := NewDirect(versionSource(), nil)
	ctx := context.Background()
	got, err := d.Versions(ctx, "/docs/a.txt", 0)
	if err != nil || got.Total != 4 || got.Searched != 4 || len(got.Versions) != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	if got.Versions[0].Snapshot.Name != "s4" || got.Versions[2].Snapshot.Name != "s1" || got.Versions[1].Node.Size != 2 {
		t.Fatalf("order or content wrong: %+v", got.Versions)
	}
	got, err = d.Versions(ctx, "docs/a.txt", 2) // the two newest only: s4 and s3
	if err != nil || got.Searched != 2 || got.Total != 4 || len(got.Versions) != 1 || got.Versions[0].Snapshot.Name != "s4" {
		t.Fatalf("limit: %+v %v", got, err)
	}
	if got, _ := d.Versions(ctx, "never", 0); len(got.Versions) != 0 || got.Searched != 4 {
		t.Fatalf("none: %+v", got)
	}
	if _, err := d.Versions(ctx, "a/../b", 0); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("invalid: %v", err)
	}
	boom := errors.New("boom")
	if _, err := NewDirect(&fakeSource{err: boom}, nil).Versions(ctx, "x", 0); !errors.Is(err, boom) {
		t.Fatalf("snapshot listing error: %v", err)
	}
}

// failingWalk lists fine but fails walking one archive.
type failingWalk struct{ *fakeSource }

func (f failingWalk) WalkEntries(ctx context.Context, archive, prefix string, fn func(adapter.Entry) error) error {
	if archive == "s2" {
		return &adapter.Error{Kind: adapter.KindLock, Op: "list-entries"}
	}
	return f.fakeSource.WalkEntries(ctx, archive, prefix, fn)
}

func TestVersionsPropagatesProbeErrors(t *testing.T) {
	d := NewDirect(failingWalk{versionSource()}, nil)
	if _, err := d.Versions(context.Background(), "docs/a.txt", 0); !errors.Is(err, adapter.KindLock) {
		t.Fatalf("%v", err)
	}
}
