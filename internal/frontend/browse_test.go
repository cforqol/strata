// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func mustJSON(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, s)
	}
	if m["schema_version"] != float64(SchemaVersion) || m["command"] == nil {
		t.Fatalf("missing schema_version or command: %v", m)
	}
	return m
}

func TestLsShortAndContextLine(t *testing.T) {
	h, _ := memHarness(t)
	if h.run("ls") != ExitOK {
		t.Fatal(h.err.String())
	}
	lines := strings.Split(strings.TrimSpace(h.out.String()), "\n")
	if lines[0] != "snapshot s-new  2024-11-22 12:00:00 UTC (2h ago)  /" || strings.Join(lines[1:], ",") != "docs/,implied/" {
		t.Fatalf("%q", lines)
	}
	h.out.Reset()
	h.run("ls", "docs")
	out := h.out.String()
	for _, want := range []string{"/docs\n", "bad?name\n", "hard\n", "keep.txt\n", "link@\n", "sub/\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b") {
		t.Error("control characters leaked")
	}
	h.out.Reset()
	if h.run("ls", "-s", "s-old", "/docs/") != ExitOK || !strings.Contains(h.out.String(), "it's $x.txt\n") || !strings.Contains(h.out.String(), "s-old") {
		t.Fatalf("older snapshot: %s", h.out.String())
	}
	h.out.Reset()
	if h.run("ls", "-s", "@~1d", "docs") != ExitOK || !strings.Contains(h.out.String(), "snapshot s-mid") {
		t.Fatalf("relative selector: %s", h.out.String())
	}
	h.out.Reset()
	h.run("ls", "docs/keep.txt")
	if !strings.HasSuffix(h.out.String(), "docs/keep.txt\n") {
		t.Fatalf("single file: %q", h.out.String())
	}
	for _, bad := range [][]string{{"ls", "a", "b"}, {"ls", "-L", "0", "-t"}, {"ls", "-x"}} {
		if h.run(bad...) != ExitConfig {
			t.Errorf("%v accepted", bad)
		}
	}
	if h.run("ls", "-s", "@~") != ExitConfig {
		t.Error("bad selector")
	}
	if h.run("ls", "docs/keep.txt/x") != ExitNotFound {
		t.Error("through a file")
	}
}

func TestLsLongAndTree(t *testing.T) {
	h, _ := memHarness(t)
	h.run("ls", "-l", "docs")
	out := h.out.String()
	for _, want := range []string{"-rw-r--r--", "keep.txt", "link -> keep.txt", "hard => docs/keep.txt", "2024-11-20 12:00", "drwxr-xr-x"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	h.out.Reset()
	h.run("ls", "-l", "-H", "docs/sub")
	if !strings.Contains(h.out.String(), "1.0 MiB") {
		t.Errorf("human sizes: %s", h.out.String())
	}
	h.out.Reset()
	h.run("ls", "-l")
	if !strings.Contains(h.out.String(), " - ") || !strings.Contains(h.out.String(), "d?????????") {
		t.Errorf("implicit directory must show unknowns: %s", h.out.String())
	}
	h.out.Reset()
	h.run("ls", "-t", "docs")
	tree := h.out.String()
	for _, want := range []string{"├── hard", "├── keep.txt", "├── link@ -> keep.txt", "└── sub/", "    └── deep.txt"} {
		if !strings.Contains(tree, want) {
			t.Errorf("tree missing %q in\n%s", want, tree)
		}
	}
	h.out.Reset()
	h.run("ls", "-t", "-L", "1", "docs")
	if strings.Contains(h.out.String(), "deep.txt") {
		t.Errorf("depth limit ignored:\n%s", h.out.String())
	}
	h.out.Reset()
	h.run("ls", "-t")
	if !strings.Contains(h.out.String(), "implied/") || !strings.Contains(h.out.String(), "x.txt") {
		t.Errorf("root tree:\n%s", h.out.String())
	}
}

func TestLsJSON(t *testing.T) {
	h, _ := memHarness(t)
	if h.run("--json", "ls", "docs") != ExitOK {
		t.Fatal(h.err.String())
	}
	m := mustJSON(t, h.out.String())
	entries := m["entries"].([]any)
	if m["command"] != "ls" || m["path"] != "docs" || len(entries) != 5 {
		t.Fatalf("%v", m)
	}
	snap := m["snapshot"].(map[string]any)
	if snap["name"] != "s-new" || snap["time"] != "2024-11-22T12:00:00Z" {
		t.Fatalf("%v", snap)
	}
	var sawInvalid, sawHard bool
	for _, e := range entries {
		em := e.(map[string]any)
		if _, ok := em["depth"]; ok {
			t.Error("depth only belongs to tree output")
		}
		sawInvalid = sawInvalid || em["name"] == "bad\x1bname"
		sawHard = sawHard || em["hardlink_of"] == "docs/keep.txt"
	}
	if !sawInvalid || !sawHard {
		t.Errorf("exact names and hardlinks must survive: %v", entries)
	}
	h.out.Reset()
	h.run("--json", "ls", "-t", "docs")
	m = mustJSON(t, h.out.String())
	deepest := 0.0
	for _, e := range m["entries"].([]any) {
		if d, _ := e.(map[string]any)["depth"].(float64); d > deepest {
			deepest = d
		}
	}
	if deepest != 2 {
		t.Errorf("tree depth: %v", deepest)
	}
}

func TestTeachingErrors(t *testing.T) {
	h, _ := memHarness(t)
	if code := h.run("ls", "docs/old.txt"); code != ExitNotFound {
		t.Fatalf("%d", code)
	}
	e := h.err.String()
	for _, want := range []string{
		"/docs/old.txt was not found in snapshot s-new (2024-11-22 12:00:00 UTC)",
		"It exists in 2 earlier snapshots:", "s-mid", "s-old", "12 B", "11 B",
		"strata get -s @=s-mid /docs/old.txt DEST", "strata cat -s @=s-mid /docs/old.txt > FILE",
	} {
		if !strings.Contains(e, want) {
			t.Errorf("missing %q in\n%s", want, e)
		}
	}
	if strings.Contains(e, "later snapshot") {
		t.Errorf("no later snapshots exist:\n%s", e)
	}
	// Names with quotes are shell-quoted in the suggested command, for cat as well.
	h.err.Reset()
	if code := h.run("cat", "docs/it's $x.txt"); code != ExitNotFound {
		t.Fatalf("%d", code)
	}
	if e := h.err.String(); !strings.Contains(e, "It exists in 1 earlier snapshot:") || !strings.Contains(e, `'/docs/it'\''s $x.txt'`) {
		t.Errorf("quoting:\n%s", e)
	}
	// Found only in a later snapshot.
	h.err.Reset()
	h.run("ls", "-s", "s-old", "docs/sub")
	if e := h.err.String(); !strings.Contains(e, "It also exists in 1 later snapshot:") || !strings.Contains(e, "@=s-new") || strings.Contains(e, "cat -s") {
		t.Errorf("later:\n%s", e)
	}
	// Found nowhere.
	h.err.Reset()
	h.run("get", "nowhere", t.TempDir())
	if e := h.err.String(); !strings.Contains(e, "No other snapshot contains it (searched the newest 3 of 3)") {
		t.Errorf("nowhere:\n%s", e)
	}
	// get and open teach too.
	h.err.Reset()
	h.run("open", "docs/old.txt")
	if !strings.Contains(h.err.String(), "It exists in 2 earlier") {
		t.Errorf("open:\n%s", h.err.String())
	}
}

func TestShellQuoteAndHelpers(t *testing.T) {
	for in, want := range map[string]string{"/a/b.txt": "/a/b.txt", "@=s-1": "@=s-1", "a b": "'a b'", "it's": `'it'\''s'`, "": "''", "$x": "'$x'", "a\nb": "'a\nb'"} {
		if got := shellQuote(in); got != want {
			t.Errorf("%q: %q want %q", in, got, want)
		}
	}
	if plural(1) != "" || plural(2) != "s" {
		t.Error("plural")
	}
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KiB", 1 << 20: "1.0 MiB", 3 << 30: "3.0 GiB"} {
		if humanSize(n) != want {
			t.Errorf("%d: %s", n, humanSize(n))
		}
	}
	if truncate("abcdef", 4) != "abc…" || truncate("abc", 4) != "abc" || truncate("abc", 0) != "abc" || truncate("日本語です", 3) != "日本…" || truncate("abc", 1) != "…" {
		t.Error("truncate")
	}
	if sanitizeName("a\x00\n\x7fb\xff") != "a???b?" {
		t.Errorf("sanitize: %q", sanitizeName("a\x00\n\x7fb\xff"))
	}
}

func TestStyleHonorsConventions(t *testing.T) {
	cases := []struct {
		name  string
		tty   bool
		env   map[string]string
		color bool
		width int
	}{
		{"pipe", false, nil, false, 0},
		{"tty", true, map[string]string{"TERM": "xterm"}, true, 80},
		{"tty NO_COLOR", true, map[string]string{"NO_COLOR": "1", "TERM": "xterm"}, false, 80},
		{"tty dumb", true, map[string]string{"TERM": "dumb"}, false, 80},
		{"tty COLUMNS", true, map[string]string{"COLUMNS": "42", "TERM": "xterm"}, true, 42},
		{"tty silly COLUMNS", true, map[string]string{"COLUMNS": "3", "TERM": "xterm"}, true, 80},
		{"pipe forced", false, map[string]string{"CLICOLOR_FORCE": "1"}, true, 0},
		{"pipe force off", false, map[string]string{"CLICOLOR_FORCE": "0"}, false, 0},
		{"forced but NO_COLOR", false, map[string]string{"CLICOLOR_FORCE": "1", "NO_COLOR": "1"}, false, 0},
	}
	for _, tc := range cases {
		h := newHarness(tc.env)
		h.app.IsTTY = tc.tty
		if st := h.app.style(); st.color != tc.color || st.width != tc.width {
			t.Errorf("%s: %+v", tc.name, st)
		}
	}
	h, _ := memHarness(t)
	h.app.IsTTY = true
	h.app.Getenv = func(k string) string { return map[string]string{"STRATA_REPO": "r", "TERM": "xterm"}[k] }
	h.run("ls", "docs")
	if !strings.Contains(h.out.String(), "\x1b[1;34msub/\x1b[0m") || !strings.Contains(h.out.String(), "\x1b[36mlink@") {
		t.Errorf("colour missing: %q", h.out.String())
	}
	if (style{}).paint("1", "x") != "x" || (style{color: true}).paint("1", "") != "" {
		t.Error("paint")
	}
}

func TestLongListingTruncatesOnNarrowTerminals(t *testing.T) {
	h, mb := memHarness(t)
	_ = mb
	h.app.IsTTY = true
	h.app.Getenv = func(k string) string {
		return map[string]string{"STRATA_REPO": "r", "TERM": "dumb", "COLUMNS": "40"}[k]
	}
	h.run("ls", "-l", "docs")
	for _, ln := range strings.Split(strings.TrimSpace(h.out.String()), "\n")[1:] {
		if n := len([]rune(ln)); n > 40 {
			t.Errorf("line wider than the terminal (%d): %q", n, ln)
		}
	}
	if !strings.Contains(h.out.String(), "…") && !strings.Contains(h.out.String(), "link -> keep") {
		t.Logf("nothing needed truncating:\n%s", h.out.String())
	}
}

func TestListJSONAndLocalTime(t *testing.T) {
	h, _ := memHarness(t)
	if h.run("--json", "list") != ExitOK {
		t.Fatal(h.err.String())
	}
	m := mustJSON(t, h.out.String())
	snaps := m["snapshots"].([]any)
	if len(snaps) != 3 || snaps[0].(map[string]any)["name"] != "s-new" || snaps[2].(map[string]any)["time"] != "2024-11-20T12:00:00Z" {
		t.Fatalf("%v", snaps)
	}
	// Human output uses the local zone; JSON stays UTC.
	est := time.FixedZone("EST", -5*3600)
	h.app.Loc = est
	h.out.Reset()
	h.run("list")
	if !strings.Contains(h.out.String(), "2024-11-22 07:00:00 EST") {
		t.Errorf("local time:\n%s", h.out.String())
	}
}

func TestUnconfiguredScreen(t *testing.T) {
	h := newHarness(nil)
	if h.run() != ExitOK {
		t.Fatal()
	}
	out := h.out.String()
	for _, want := range []string{"not set up yet", "strata init --repo-path", "strata --repo /path/to/repo list"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(strings.ToLower(out), "panic") || strings.Contains(out, "goroutine") {
		t.Error("stack trace on the home screen")
	}
	h = newHarness(nil)
	if h.run("--json") != ExitOK {
		t.Fatal()
	}
	m := mustJSON(t, h.out.String())
	if m["command"] != "home" || m["configured"] != false || !strings.Contains(m["setup_command"].(string), "strata init") {
		t.Fatalf("%v", m)
	}
}

func TestGet(t *testing.T) {
	h, mb := memHarness(t)
	dest := t.TempDir()
	if code := h.run("get", "docs/keep.txt", dest); code != ExitOK {
		t.Fatalf("%d %s", code, h.err.String())
	}
	if b, err := os.ReadFile(filepath.Join(dest, "keep.txt")); err != nil || string(b) != "restored s-new:docs/keep.txt" {
		t.Fatalf("%q %v", b, err)
	}
	if !strings.Contains(h.out.String(), "Restored /docs/keep.txt from snapshot s-new") {
		t.Errorf("%q", h.out.String())
	}
	// Destination is a new name.
	renamed := filepath.Join(dest, "renamed.txt")
	if code := h.run("get", "-s", "s-old", "docs/old.txt", renamed); code != ExitOK {
		t.Fatalf("%d %s", code, h.err.String())
	}
	if b, _ := os.ReadFile(renamed); string(b) != "restored s-old:docs/old.txt" {
		t.Fatalf("%q", b)
	}
	// A folder.
	if code := h.run("get", "docs", dest); code != ExitOK {
		t.Fatalf("%d %s", code, h.err.String())
	}
	if b, err := os.ReadFile(filepath.Join(dest, "docs", "inner.txt")); err != nil || string(b) != "inner" {
		t.Fatalf("%q %v", b, err)
	}
	// Never overwrites.
	h.err.Reset()
	before := len(mb.restores)
	if code := h.run("get", "docs/keep.txt", dest); code != ExitRepo || !strings.Contains(h.err.String(), "never overwrites") || len(mb.restores) != before {
		t.Fatalf("%d %q", code, h.err.String())
	}
	// Missing destination folder, root path, usage, nothing left behind.
	if code := h.run("get", "docs/keep.txt", filepath.Join(dest, "no", "such", "x")); code == ExitOK {
		t.Error("missing parent accepted")
	}
	if h.run("get", "/", dest) != ExitConfig || h.run("get", "docs/keep.txt") != ExitConfig {
		t.Error("bad usage accepted")
	}
	entries, _ := os.ReadDir(dest)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".strata-restore-") {
			t.Errorf("temporary restore directory left behind: %s", e.Name())
		}
	}
	// Warnings are a partial success; JSON describes the result.
	mb.restoreW = true
	h.out.Reset()
	h.err.Reset()
	if code := h.run("--json", "get", "docs/keep.txt", filepath.Join(dest, "w.txt")); code != ExitPartial {
		t.Fatalf("%d", code)
	}
	m := mustJSON(t, h.out.String())
	if m["warnings"] != true || m["exit_code"] != float64(ExitPartial) || m["kind"] != "file" {
		t.Fatalf("%v", m)
	}
	if !strings.Contains(h.err.String(), "attributes") {
		t.Errorf("%q", h.err.String())
	}
}

type failingRestore struct{ *memBackend }

func (f failingRestore) Restore(context.Context, string, string, string) (bool, error) {
	return false, errors.New("disk full")
}

type emptyRestore struct{ *memBackend }

func (f emptyRestore) Restore(context.Context, string, string, string) (bool, error) {
	return false, nil
}

func TestGetFailures(t *testing.T) {
	h, mb := memHarness(t)
	dest := t.TempDir()
	h.app.Open = func(Settings, *slog.Logger) (Backend, error) { return failingRestore{mb}, nil }
	if code := h.run("get", "docs/keep.txt", dest); code != ExitRepo || !strings.Contains(h.err.String(), "disk full") {
		t.Fatalf("%d %q", code, h.err.String())
	}
	h.app.Open = func(Settings, *slog.Logger) (Backend, error) { return emptyRestore{mb}, nil }
	h.err.Reset()
	if code := h.run("get", "docs/keep.txt", dest); code != ExitRepo || !strings.Contains(h.err.String(), "restored nothing") {
		t.Fatalf("%d %q", code, h.err.String())
	}
}

func TestOpen(t *testing.T) {
	h, _ := memHarness(t)
	var opened []string
	h.app.Opener = func(_ context.Context, p string) error { opened = append(opened, p); return nil }
	tmp := t.TempDir()
	h.app.TempDir = func() string { return tmp }
	// An old copy is pruned, a recent one kept.
	base := filepath.Join(tmp, "strata-open-"+strconv.Itoa(os.Getuid()))
	old, recent := filepath.Join(base, "copy-old"), filepath.Join(base, "copy-recent")
	for _, p := range []string{old, recent} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	past := h.app.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	if code := h.run("open", "docs/keep.txt"); code != ExitOK || len(opened) != 1 {
		t.Fatalf("%d %q %s", code, opened, h.err.String())
	}
	if b, err := os.ReadFile(opened[0]); err != nil || string(b) != "restored s-new:docs/keep.txt" || filepath.Base(opened[0]) != "keep.txt" {
		t.Fatalf("%q %v", b, err)
	}
	if exists(old) || !exists(recent) {
		t.Errorf("pruning: old=%v recent=%v", exists(old), exists(recent))
	}
	if !strings.Contains(h.out.String(), "temporary copy") {
		t.Errorf("%q", h.out.String())
	}
	h.app.Opener = func(context.Context, string) error { return errors.New("xdg-open is not installed") }
	h.err.Reset()
	if code := h.run("open", "docs/keep.txt"); code != ExitRepo || !strings.Contains(h.err.String(), "The copy is at") {
		t.Fatalf("%d %q", code, h.err.String())
	}
	if h.run("open") != ExitConfig || h.run("--json", "open", "x") != ExitConfig || h.run("open", "/") != ExitConfig {
		t.Error("bad usage accepted")
	}
}

func TestRunJSON(t *testing.T) {
	h := newHarness(map[string]string{"STRATA_REPO": "r"})
	h.be.createRes.Name, h.be.createRes.ID, h.be.createRes.Files = "n", "id", 3
	if h.run("--json", "run", "p") != ExitOK {
		t.Fatal(h.err.String())
	}
	m := mustJSON(t, h.out.String())
	if m["command"] != "run" || m["files"] != float64(3) || m["warnings"] != false || m["snapshot"].(map[string]any)["id"] != "id" {
		t.Fatalf("%v", m)
	}
}
