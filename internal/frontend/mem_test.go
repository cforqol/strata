// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/core"
)

// memSource is an in-memory repository: real core logic over canned entries.
type memSource struct {
	archives []adapter.ArchiveInfo
	entries  map[string][]adapter.Entry
}

func (m *memSource) ListArchives(context.Context) (adapter.Listing, error) {
	return adapter.Listing{Archives: m.archives}, nil
}

func (m *memSource) WalkEntries(_ context.Context, archive, prefix string, fn func(adapter.Entry) error) error {
	es, ok := m.entries[archive]
	if !ok {
		return &adapter.Error{Kind: adapter.KindNotFound, Op: "list-entries"}
	}
	for _, e := range es {
		if prefix != "" && e.Path != prefix && !strings.HasPrefix(e.Path, prefix+"/") {
			continue
		}
		if err := fn(e); err != nil {
			return err
		}
	}
	return nil
}

func (m *memSource) Extract(_ context.Context, archive, p string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("bytes of " + archive + ":" + p)), nil
}

// memBackend adds the non-core operations; Restore materializes marker files.
type memBackend struct {
	*core.Direct
	restores []string
	restoreW bool
}

func (m *memBackend) Create(context.Context, string, []string, adapter.CreateOptions) (adapter.CreateResult, error) {
	return adapter.CreateResult{}, nil
}
func (m *memBackend) InitRepo(context.Context, string) error  { return nil }
func (m *memBackend) ExportKey(context.Context, string) error { return nil }
func (m *memBackend) Restore(_ context.Context, snapshot, p, dest string) (bool, error) {
	m.restores = append(m.restores, snapshot+":"+p)
	target := filepath.Join(dest, filepath.Base(p))
	if strings.HasSuffix(p, "dir") || strings.HasSuffix(p, "docs") {
		if err := os.MkdirAll(target, 0o750); err != nil {
			return false, err
		}
		return m.restoreW, os.WriteFile(filepath.Join(target, "inner.txt"), []byte("inner"), 0o600)
	}
	return m.restoreW, os.WriteFile(target, []byte("restored "+snapshot+":"+p), 0o600)
}

func f(p string, size int64, mt time.Time) adapter.Entry {
	return adapter.Entry{Path: p, Type: adapter.NodeFile, Size: size, MTime: mt, Mode: "-rw-r--r--"}
}
func d(p string, mt time.Time) adapter.Entry {
	return adapter.Entry{Path: p, Type: adapter.NodeDir, MTime: mt, Mode: "drwxr-xr-x"}
}

var t0 = time.Date(2024, 11, 20, 12, 0, 0, 0, time.UTC)

// newMem builds three snapshots: old (has old.txt), mid, new (old.txt removed).
func newMem() *memBackend {
	src := &memSource{
		archives: []adapter.ArchiveInfo{
			{Name: "s-old", ID: "1", Time: t0}, {Name: "s-mid", ID: "2", Time: t0.Add(24 * time.Hour)}, {Name: "s-new", ID: "3", Time: t0.Add(48 * time.Hour)},
		},
		entries: map[string][]adapter.Entry{
			"s-old": {d("docs", t0), f("docs/old.txt", 11, t0), f("docs/keep.txt", 5, t0), f("docs/it's $x.txt", 1, t0)},
			"s-mid": {d("docs", t0), f("docs/old.txt", 12, t0), f("docs/keep.txt", 5, t0)},
			"s-new": {
				d("docs", t0), f("docs/keep.txt", 7, t0), d("docs/sub", t0), f("docs/sub/deep.txt", 1<<20, t0),
				{Path: "docs/link", Type: adapter.NodeSymlink, LinkTarget: "keep.txt", Mode: "lrwxrwxrwx", MTime: t0},
				{Path: "docs/hard", Type: adapter.NodeFile, HardlinkOf: "docs/keep.txt", Mode: "-rw-r--r--", MTime: t0},
				f("docs/bad\x1bname", 2, t0), f("implied/x.txt", 3, t0),
			},
		},
	}
	return &memBackend{Direct: core.NewDirect(src, slog.New(slog.DiscardHandler))}
}

// memHarness runs the app against newMem at a fixed clock in UTC.
func memHarness(t *testing.T) (*harness, *memBackend) {
	t.Helper()
	h := newHarness(map[string]string{"STRATA_REPO": "r"})
	mb := newMem()
	h.app.Open = func(Settings, *slog.Logger) (Backend, error) { return mb, nil }
	h.app.Now = func() time.Time { return t0.Add(50 * time.Hour) }
	h.app.Loc = time.UTC
	h.app.TempDir = func() string { return t.TempDir() }
	return h, mb
}
