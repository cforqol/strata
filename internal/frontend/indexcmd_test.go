// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/borgtest"
)

// indexHarness is a harness over a real borg repository with the index on.
func indexHarness(t *testing.T, fx *borgtest.Fixture, idxPath string) *harness {
	t.Helper()
	h := newHarness(map[string]string{"STRATA_REPO": fx.Repo})
	h.app.Now = time.Now
	h.app.IndexPath = func() string { return idxPath }
	h.app.Open = func(s Settings, log *slog.Logger) (Backend, error) {
		cl, err := adapter.NewClient(adapter.Config{Bin: fx.Bin, Repo: s.Repo, Env: fx.Env, Logger: log})
		if err != nil {
			return nil, err
		}
		return newBorg(cl, s.IndexPath, log), nil
	}
	return h
}

func TestIntegrationFindHistoryDrillIndex(t *testing.T) {
	t.Parallel()
	fx := borgtest.New(t)
	base := t.TempDir()
	src := filepath.Join(base, "src")
	if err := os.MkdirAll(filepath.Join(src, "docs"), 0o750); err != nil {
		t.Fatal(err)
	}
	write := func(rel, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(src, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("docs/report.txt", "v1")
	write("docs/old.txt", "old")
	write("big.bin", strings.Repeat("x", 5<<20))
	write("empty", "")
	idx := filepath.Join(base, "state", "idx.sqlite")
	rel := strings.TrimPrefix(src, "/")
	h := indexHarness(t, fx, idx)
	if code := h.run("run", "--name", "job-one", src); code != ExitOK {
		t.Fatalf("run: %d %s", code, h.err.String())
	}
	time.Sleep(1100 * time.Millisecond)
	if err := os.Remove(filepath.Join(src, "docs", "old.txt")); err != nil {
		t.Fatal(err)
	}
	write("docs/report.txt", "version two")
	if code := h.run("run", "--name", "job-two", src); code != ExitOK {
		t.Fatalf("run: %d %s", code, h.err.String())
	}

	// First search: slow once, says so, still correct.
	h.out.Reset()
	h.err.Reset()
	if code := h.run("find", "report"); code != ExitOK {
		t.Fatalf("find: %d %s", code, h.err.String())
	}
	if !strings.Contains(h.err.String(), "first search") || !strings.Contains(h.out.String(), "report.txt") || !strings.Contains(h.out.String(), "2 version(s) in 2 snapshot(s)") {
		t.Fatalf("first find:\nstdout: %s\nstderr: %s", h.out.String(), h.err.String())
	}
	// Second search: nothing to say, no indexing.
	h.out.Reset()
	h.err.Reset()
	if code := h.run("find", "--deleted", "old"); code != ExitOK || !strings.Contains(h.out.String(), "old.txt") || !strings.Contains(h.out.String(), "deleted (last seen in job-one)") || strings.Contains(h.err.String(), "index") {
		t.Fatalf("deleted find: %d\n%s\n%s", code, h.out.String(), h.err.String())
	}
	// JSON.
	h.out.Reset()
	if code := h.run("--json", "find", "--all-versions", "report.txt"); code != ExitOK {
		t.Fatal(h.err.String())
	}
	var doc struct {
		SchemaVersion int    `json:"schema_version"`
		Command       string `json:"command"`
		Hits          []struct {
			Path        string `json:"path"`
			Snapshots   int    `json:"snapshots"`
			Occurrences []any  `json:"occurrences"`
		} `json:"hits"`
		Coverage struct {
			Indexed, Total int
			Unindexed      []string
		} `json:"coverage"`
	}
	if err := json.Unmarshal(h.out.Bytes(), &doc); err != nil || doc.Command != "find" || len(doc.Hits) != 1 || len(doc.Hits[0].Occurrences) != 2 || doc.Coverage.Indexed != 2 || len(doc.Coverage.Unindexed) != 0 {
		t.Fatalf("json: %v\n%s", err, h.out.String())
	}
	// Filters and errors.
	h.out.Reset()
	if code := h.run("find", "--min-size", "1M", "-n", "5", "bin"); code != ExitOK || !strings.Contains(h.out.String(), "big.bin") {
		t.Fatalf("size filter: %s", h.out.String())
	}
	for _, bad := range [][]string{{"find"}, {"find", "--min-size", "huge", "x"}, {"find", "--after", "yesterday", "x"}, {"find", "--latest", "--deleted", "x"}} {
		if code := h.run(bad...); code != ExitConfig {
			t.Errorf("%v: code %d", bad, code)
		}
	}

	// History: where it changed and where it vanished.
	h.out.Reset()
	if code := h.run("history", rel+"/docs/old.txt"); code != ExitOK || !strings.Contains(h.out.String(), "gone") || !strings.Contains(h.out.String(), "added") {
		t.Fatalf("history: %s %s", h.out.String(), h.err.String())
	}
	h.out.Reset()
	if code := h.run("history", rel+"/docs/report.txt"); code != ExitOK || !strings.Contains(h.out.String(), "modified") {
		t.Fatalf("history: %s", h.out.String())
	}
	h.out.Reset()
	if code := h.run("--json", "history", rel+"/docs/old.txt"); code != ExitOK || !strings.Contains(h.out.String(), `"change": "removed"`) {
		t.Fatalf("history json: %s", h.out.String())
	}

	// Index status, a new snapshot, no-index search reporting the gap.
	h.out.Reset()
	if code := h.run("index", "--status"); code != ExitOK || !strings.Contains(h.out.String(), "2 of 2") || !strings.Contains(h.out.String(), "agree") {
		t.Fatalf("status: %s", h.out.String())
	}
	time.Sleep(1100 * time.Millisecond)
	if code := h.run("run", "--name", "job-three", src); code != ExitOK {
		t.Fatal(h.err.String())
	}
	h.out.Reset()
	h.err.Reset()
	if code := h.run("find", "--no-index", "report"); code != ExitOK || !strings.Contains(h.err.String(), "1 of 3 snapshot(s) are not indexed") {
		t.Fatalf("no-index: %s %s", h.out.String(), h.err.String())
	}
	h.out.Reset()
	if code := h.run("--json", "index", "--status"); code != ExitOK || !strings.Contains(h.out.String(), `"unindexed": [`+"\n"+`    "job-three"`) {
		t.Fatalf("status json: %s", h.out.String())
	}
	h.out.Reset()
	if code := h.run("index"); code != ExitOK || !strings.Contains(h.out.String(), "3 of 3") {
		t.Fatalf("index: %s %s", h.out.String(), h.err.String())
	}
	// Rebuild and the detached background mode.
	if code := h.run("index", "--rebuild"); code != ExitOK {
		t.Fatal(h.err.String())
	}
	if code := h.run("index", "--background"); code != ExitOK {
		t.Fatal(h.err.String())
	}
	if code := h.run("index", "extra"); code != ExitConfig {
		t.Fatalf("index extra: %d", code)
	}

	// Restore drill: all size classes present, everything verifies, temp dir gone.
	tmp := t.TempDir()
	h.app.TempDir = func() string { return tmp }
	h.out.Reset()
	if code := h.run("drill", "-n", "2"); code != ExitOK || !strings.Contains(h.out.String(), "ok: the sample restored and matched") {
		t.Fatalf("drill: %d\n%s\n%s", code, h.out.String(), h.err.String())
	}
	if !strings.Contains(h.out.String(), "file(s)") {
		t.Fatalf("drill output: %s", h.out.String())
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Fatalf("drill left files behind: %v", left)
	}
	h.out.Reset()
	if code := h.run("--json", "drill", "-s", "job-one", "--seed", "7"); code != ExitOK || !strings.Contains(h.out.String(), `"ok": true`) {
		t.Fatalf("drill json: %s %s", h.out.String(), h.err.String())
	}
	if code := h.run("drill", "-n", "0"); code != ExitConfig {
		t.Fatalf("drill -n 0: %d", code)
	}
	if code := h.run("drill", "-s", "nope"); code == ExitOK {
		t.Fatal("unknown snapshot accepted")
	}
}

func TestIndexDisabledExplains(t *testing.T) {
	fx := borgtest.Shared(t)
	h := indexHarness(t, fx, "")
	for _, c := range [][]string{{"find", "x"}, {"history", "x"}, {"drill"}, {"index"}} {
		h.err.Reset()
		if code := h.run(c...); code == ExitOK || !strings.Contains(h.err.String(), "index is disabled") {
			t.Errorf("%v: code %d, %s", c, code, h.err.String())
		}
	}
	// A backend that cannot index says the same.
	h2 := newHarness(map[string]string{"STRATA_REPO": "r"})
	if code := h2.run("find", "x"); code == ExitOK || !strings.Contains(h2.err.String(), "index is disabled") {
		t.Errorf("fake backend: %d %s", code, h2.err.String())
	}
}

func TestBackgroundIndexingScheduledAfterFallThrough(t *testing.T) {
	t.Parallel()
	fx := borgtest.New(t)
	base := t.TempDir()
	src := filepath.Join(base, "src")
	if err := os.MkdirAll(src, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := indexHarness(t, fx, filepath.Join(base, "idx.sqlite"))
	var spawned [][]string
	h.app.Spawn = func(args []string) error { spawned = append(spawned, args); return nil }
	if code := h.run("run", "--name", "s1", src); code != ExitOK {
		t.Fatal(h.err.String())
	}
	rel := strings.TrimPrefix(src, "/")
	// Browsing an unindexed snapshot answers at once from the repository and schedules indexing.
	h.out.Reset()
	if code := h.run("ls", rel); code != ExitOK || !strings.Contains(h.out.String(), "a.txt") {
		t.Fatalf("ls: %s %s", h.out.String(), h.err.String())
	}
	if len(spawned) != 1 || strings.Join(spawned[0], " ") != "--repo "+fx.Repo+" index --background" {
		t.Fatalf("spawned = %v", spawned)
	}
	// The detached run indexes; then browsing is served by the index and nothing is scheduled.
	if code := h.run("index", "--background"); code != ExitOK {
		t.Fatal(h.err.String())
	}
	spawned = nil
	h.out.Reset()
	if code := h.run("ls", rel); code != ExitOK || !strings.Contains(h.out.String(), "a.txt") || len(spawned) != 0 {
		t.Fatalf("indexed ls: %s %v", h.out.String(), spawned)
	}
	// Opt-out via the environment: the index is not even opened.
	h.app.Getenv = func(k string) string {
		return map[string]string{"STRATA_REPO": fx.Repo, "STRATA_NO_INDEX": "1"}[k]
	}
	if code := h.run("ls", rel); code != ExitOK || len(spawned) != 0 {
		t.Fatalf("no-index ls: %d %v", code, spawned)
	}
	_ = context.Background
}

func TestParseSizeAndWhen(t *testing.T) {
	for in, want := range map[string]int64{"512": 512, "10K": 10 << 10, "1.5M": 3 << 19, "2g": 2 << 30, "1MiB": 1 << 20, "0": 0, " 3KB ": 3 << 10} {
		if got, err := parseSize(in); err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "x", "-1", "1X", "1e30T"} {
		if _, err := parseSize(in); err == nil {
			t.Errorf("parseSize(%q) accepted", in)
		}
	}
	h := newHarness(nil)
	d, err := h.app.parseWhen("2024-11-20", false)
	if err != nil || !d.Equal(time.Date(2024, 11, 20, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("lower bound: %v %v", d, err)
	}
	d, _ = h.app.parseWhen("2024-11-20", true)
	if !d.Equal(time.Date(2024, 11, 20, 23, 59, 59, 999999999, time.UTC)) {
		t.Errorf("upper bound includes the day: %v", d)
	}
	if d, err := h.app.parseWhen("2024-11-20T15:04", true); err != nil || d.Hour() != 15 {
		t.Errorf("time: %v %v", d, err)
	}
	if _, err := h.app.parseWhen("soon", false); err == nil {
		t.Error("garbage accepted")
	}
}

// drillFailingRestore makes the restore half of the drill fail.
type drillFailingRestore struct{ borgBackend }

func (drillFailingRestore) Restore(context.Context, string, string, string) (bool, error) {
	return false, errors.New("disk on fire")
}

func TestDrillReportsFailures(t *testing.T) {
	t.Parallel()
	fx := borgtest.New(t)
	base := t.TempDir()
	src := filepath.Join(base, "src")
	if err := os.MkdirAll(src, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := indexHarness(t, fx, filepath.Join(base, "idx.sqlite"))
	if code := h.run("run", "--name", "s1", src); code != ExitOK {
		t.Fatal(h.err.String())
	}
	open := h.app.Open
	h.app.Open = func(s Settings, log *slog.Logger) (Backend, error) {
		b, err := open(s, log)
		if err != nil {
			return nil, err
		}
		return drillFailingRestore{b.(borgBackend)}, nil
	}
	h.out.Reset()
	if code := h.run("drill"); code != ExitRepo || !strings.Contains(h.out.String(), "FAILED") || !strings.Contains(h.out.String(), "disk on fire") {
		t.Fatalf("drill: %d\n%s", code, h.out.String())
	}
	h.out.Reset()
	if code := h.run("--json", "drill"); code != ExitRepo || !strings.Contains(h.out.String(), `"ok": false`) {
		t.Fatalf("drill json: %d %s", code, h.out.String())
	}
}

func TestFindMaxSizeZeroMeansEmptyFiles(t *testing.T) {
	t.Parallel()
	fx := borgtest.New(t)
	base := t.TempDir()
	src := filepath.Join(base, "src")
	if err := os.MkdirAll(src, 0o750); err != nil {
		t.Fatal(err)
	}
	for n, body := range map[string]string{"empty.txt": "", "full.txt": "content"} {
		if err := os.WriteFile(filepath.Join(src, n), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h := indexHarness(t, fx, filepath.Join(base, "idx.sqlite"))
	if code := h.run("run", "--name", "s1", src); code != ExitOK {
		t.Fatal(h.err.String())
	}
	h.out.Reset()
	if code := h.run("find", "--max-size", "0", "txt"); code != ExitOK || !strings.Contains(h.out.String(), "empty.txt") || strings.Contains(h.out.String(), "full.txt") {
		t.Fatalf("max-size 0: %s %s", h.out.String(), h.err.String())
	}
}
