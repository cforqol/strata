// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cforqol/strata/internal/core"
)

func TestTokenize(t *testing.T) {
	for in, want := range map[string][]string{
		`ls docs`:                  {"ls", "docs"},
		`  cd   "my docs"  `:       {"cd", "my docs"},
		`cat it\'s\ $x.txt`:        {"cat", "it's $x.txt"},
		`cat 'a "b" c'`:            {"cat", `a "b" c`},
		`get "a\"b" ""`:            {"get", `a"b`, ""},
		`echo\ x`:                  {"echo x"},
		``:                         nil,
		"ls \t docs":               {"ls", "docs"},
		`cat $HOME \* ~`:           {"cat", "$HOME", "*", "~"},
		`find "unicode é" --job j`: {"find", "unicode é", "--job", "j"},
	} {
		got, err := tokenize(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("tokenize(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{`cat 'x`, `cat "x`, `cat x\`} {
		if _, err := tokenize(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestJoinNeverEscapesTheTop(t *testing.T) {
	for _, tc := range [][3]string{
		{"docs", "sub", "docs/sub"}, {"docs/sub", "..", "docs"}, {"docs", "../..", ""}, {"", "..", ""}, {"docs", "/other/x", "other/x"},
		{"docs", ".", "docs"}, {"docs", "a//b/./c", "docs/a/b/c"}, {"a/b", "../../../../x", "x"}, {"", "", ""},
	} {
		if got := join(tc[0], tc[1]); got != tc[2] {
			t.Errorf("join(%q,%q) = %q, want %q", tc[0], tc[1], got, tc[2])
		}
	}
}

// shellRun feeds script to `strata shell` against the in-memory repository.
func shellRun(t *testing.T, script string) (string, string, int) {
	t.Helper()
	h, _ := memHarness(t)
	h.app.In = strings.NewReader(script)
	code := h.run("shell")
	return h.out.String(), h.err.String(), code
}

func TestShellNavigationAndRetrieval(t *testing.T) {
	out, errs, code := shellRun(t, strings.Join([]string{
		"pwd",
		"cd docs",
		"pwd",
		"ls",
		"cd sub",
		"ls -l",
		"cd ..",
		"cd -",
		"cat deep.txt",
		"cd /",
		"ls docs",
		"cd docs/..",
		"ls docs/sub",
	}, "\n"))
	if code != ExitOK {
		t.Fatalf("exit %d\n%s", code, errs)
	}
	for _, want := range []string{"snapshot s-new", "/docs", "keep.txt", "sub", "deep.txt", "bytes of s-new:docs/sub/deep.txt"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if errs != "" {
		t.Errorf("unexpected stderr: %s", errs)
	}
}

func TestShellSnapshotSwitching(t *testing.T) {
	out, errs, code := shellRun(t, strings.Join([]string{
		"cd docs",
		"ls",
		"snap s-old",
		"ls",
		"snap",
		"newer",
		"older",
		"older",
		"snap @latest",
		"snaps",
		"cd sub",
		"snap s-old",
		"pwd",
		"newer",
		"newer",
		"newer",
	}, "\n"))
	if code != ExitOK {
		t.Fatal(code, errs)
	}
	// s-old still has old.txt; the sub folder only exists in s-new, so the shell falls back to /docs.
	if !strings.Contains(out, "old.txt") {
		t.Errorf("old.txt visible in the old snapshot:\n%s", out)
	}
	for _, want := range []string{"staying at /docs", "s-mid", "already the oldest", "already the newest", "does not exist in s-old"} {
		if !strings.Contains(errs+out, want) {
			t.Errorf("missing %q\nout:\n%s\nerr:\n%s", want, out, errs)
		}
	}
}

func TestShellErrorsDoNotEndTheSession(t *testing.T) {
	out, errs, code := shellRun(t, strings.Join([]string{
		"cd nope",
		"cd docs/keep.txt",
		"cat missing.txt",
		"frobnicate",
		"cat 'unterminated",
		"snap not-a-snapshot",
		"cd a b",
		"# a comment",
		"",
		"help",
		"ls docs",
		"exit",
		"ls should-not-run",
	}, "\n"))
	if code != ExitConfig { // a script reports the status of its last failing command
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{`unknown command "frobnicate"`, "unterminated", "not a directory", "usage: cd"} {
		if !strings.Contains(errs, want) {
			t.Errorf("missing %q in stderr:\n%s", want, errs)
		}
	}
	if !strings.Contains(out, "Navigation") || !strings.Contains(out, "keep.txt") || strings.Contains(out+errs, "should-not-run") {
		t.Errorf("stdout:\n%s", out)
	}
}

func TestShellGetAndHistoryAndFind(t *testing.T) {
	h, mb := memHarness(t)
	dest := t.TempDir()
	h.app.In = strings.NewReader("cd docs\nget keep.txt " + dest + "\nhistory keep.txt\nfind nothing-here\n")
	if code := h.run("shell"); code != ExitRepo { // history and find fail without an index: the script says so
		t.Fatal(code, h.err.String())
	}
	if len(mb.restores) != 1 || mb.restores[0] != "s-new:docs/keep.txt" {
		t.Fatalf("restores %v", mb.restores)
	}
	if _, err := os.Stat(filepath.Join(dest, "keep.txt")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.err.String(), "index") { // the in-memory backend has no index: said plainly, session goes on
		t.Errorf("history/find without an index must explain: %s", h.err.String())
	}
}

func TestShellRejectsArgsAndJSON(t *testing.T) {
	h, _ := memHarness(t)
	if code := h.run("shell", "x"); code != ExitConfig {
		t.Fatalf("args: %d", code)
	}
	if code := h.run("--json", "shell"); code != ExitConfig {
		t.Fatalf("json: %d", code)
	}
}

func TestShellPrompt(t *testing.T) {
	h, _ := memHarness(t)
	b, _ := h.app.Open(Settings{}, nil)
	snaps, _ := b.Snapshots(t.Context())
	s := &shell{a: h.app, b: b, snap: snaps[0], cwd: "docs/sub"}
	p, w := s.promptText(style{})
	if p != "strata [s-new  2024-11-22 12:00:00 UTC, 2h ago] /docs/sub> " || w != len([]rune(p)) {
		t.Errorf("prompt %q (%d)", p, w)
	}
	c, w2 := s.promptText(style{color: true})
	if !strings.Contains(c, "\x1b[") || w2 != w {
		t.Errorf("coloured prompt keeps the visible width: %q %d vs %d", c, w2, w)
	}
	s.snap.Name = "bad\x1bname"
	if p, _ := s.promptText(style{}); strings.Contains(p, "\x1b") {
		t.Errorf("hostile names must not reach the terminal: %q", p)
	}
}

func TestShellRewrite(t *testing.T) {
	s := &shell{snap: core.Snapshot{Name: "snap-1"}, cwd: "docs"}
	for _, tc := range []struct {
		cmd  string
		args []string
		want []string
	}{
		{"ls", nil, []string{"-s", "snap-1", "docs"}},
		{"ls", []string{"-l", "sub"}, []string{"-s", "snap-1", "-l", "docs/sub"}},
		{"ls", []string{"-t", "-L", "2", ".."}, []string{"-s", "snap-1", "-t", "-L", "2", "."}},
		{"ls", []string{"-s", "@~3d", "/x"}, []string{"-s", "@~3d", "x"}},
		{"cat", []string{"a.txt"}, []string{"-s", "snap-1", "docs/a.txt"}},
		{"get", []string{"a.txt", "../local"}, []string{"-s", "snap-1", "docs/a.txt", "../local"}},
		{"get", []string{"--", "a.txt", "-dest"}, []string{"-s", "snap-1", "--", "docs/a.txt", "./-dest"}},
		{"cat", []string{"--", "-weird"}, []string{"-s", "snap-1", "--", "docs/-weird"}},
		{"cat", []string{"./-s"}, []string{"-s", "snap-1", "docs/-s"}},
		{"cat", []string{"../-s"}, []string{"-s", "snap-1", "./-s"}},
		{"ls", []string{"/-x"}, []string{"-s", "snap-1", "./-x"}},
		{"history", []string{"a.txt"}, []string{"docs/a.txt"}},
	} {
		if got := s.rewrite(tc.cmd, tc.args); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("rewrite(%s %q) = %q, want %q", tc.cmd, tc.args, got, tc.want)
		}
	}
}

func TestCompletion(t *testing.T) {
	h, _ := memHarness(t)
	b, _ := h.app.Open(Settings{}, nil)
	snaps, _ := b.Snapshots(t.Context())
	s := &shell{a: h.app, b: b, snap: snaps[0], cwd: "docs"}
	comp := func(line string) ([]string, int) { return s.complete([]rune(line), len([]rune(line))) }
	for _, tc := range []struct {
		line  string
		want  []string
		start int
	}{
		{"hi", []string{"history"}, 0},
		{"s", []string{"snap", "snaps"}, 0},
		{"cd ", []string{"sub/"}, 3},
		{"cd s", []string{"sub/"}, 3},
		{"cat ", []string{"hard", "keep.txt", "link", "sub/"}, 4},
		{"cat k", []string{"keep.txt"}, 4},
		{"ls sub/", []string{"sub/deep.txt"}, 3},
		{"cat sub/d", []string{"sub/deep.txt"}, 4},
		{"cat /docs/ke", []string{"/docs/keep.txt"}, 4},
		{"snap s-", []string{"s-mid", "s-new", "s-old"}, 5},
		{"snap @l", []string{"@latest"}, 5},
		{"ls -", []string{"-H", "-L", "-l", "-t"}, 3},
		{"get keep.txt ", nil, 13},
		{"find --j", []string{"--job"}, 5},
		{"cat nothing", nil, 4},
		{"frob x", nil, 5},
	} {
		got, start := comp(tc.line)
		if len(got) == 0 && len(tc.want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, tc.want) || start != tc.start {
			t.Errorf("complete(%q) = %q @%d, want %q @%d", tc.line, got, start, tc.want, tc.start)
		}
	}
	// Names with spaces and quotes are escaped so they tokenize back to themselves.
	s.snap = snaps[2] // s-old has "it's $x.txt"
	got, _ := comp("cat i")
	if len(got) != 1 || got[0] != `it\'s\ $x.txt` {
		t.Fatalf("escaped candidate %q", got)
	}
	back, _ := tokenize("cat " + got[0])
	if back[1] != "it's $x.txt" {
		t.Errorf("round trip: %q", back)
	}
	// Hidden files only when asked for.
	if got, _ := comp("cat ."); len(got) != 0 {
		t.Errorf("dot: %q", got)
	}
}

func TestLineEditor(t *testing.T) {
	run := func(input string, complete completeFunc, hist []string) (string, string, []string, error) {
		var out bytes.Buffer
		e := &lineEditor{in: bufio.NewReader(strings.NewReader(input)), out: &out, prompt: "> ", promptWidth: 2, complete: complete, history: hist}
		line, err := e.readLine()
		return line, out.String(), e.history, err
	}
	cases := []struct {
		name, in, want string
	}{
		{"plain", "hello\r", "hello"},
		{"backspace", "helx\x7flo\r", "hello"},
		{"home and insert", "ello\x01h\r", "hello"},
		{"arrows", "hllo\x1b[D\x1b[D\x1b[Dxe\r", "hxello"},
		{"right arrow", "ab\x1b[D\x1b[C\x1b[Cc\r", "abc"},
		{"kill to end", "hello\x1b[D\x1b[D\x0b\r", "hel"},
		{"kill to start", "hello\x1b[D\x1b[D\x15\r", "lo"},
		{"end", "ab\x01\x05c\r", "abc"},
		{"delete key", "abc\x01\x1b[3~\r", "bc"},
		{"ctrl-d deletes under cursor", "abc\x01\x04\r", "bc"},
		{"utf8", "é日本\x7f\r", "é日"},
		{"newline ends too", "x\n", "x"},
		{"unknown escapes ignored", "a\x1b[Zb\r", "ab"},
	}
	for _, tc := range cases {
		got, _, _, err := run(tc.in, nil, nil)
		if err != nil || got != tc.want {
			t.Errorf("%s: %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
	if _, _, _, err := run("\x04", nil, nil); !errors.Is(err, io.EOF) {
		t.Errorf("ctrl-d on empty: %v", err)
	}
	if _, _, _, err := run("abc\x03", nil, nil); !errors.Is(err, errInterrupt) {
		t.Errorf("ctrl-c: %v", err)
	}
	if line, _, _, err := run("last", nil, nil); err != nil || line != "last" {
		t.Errorf("EOF with pending text returns it: %q %v", line, err)
	}
	// History: up twice, down once.
	line, _, hist, _ := run("\x1b[A\x1b[A\x1b[B\r", nil, []string{"first", "second"})
	if line != "second" || len(hist) != 2 {
		t.Errorf("history navigation: %q %v", line, hist)
	}
	line, _, _, _ = run("typed\x1b[A\x1b[B\r", nil, []string{"first"})
	if line != "typed" {
		t.Errorf("down past the end restores the typed text: %q", line)
	}
	if _, _, hist, _ := run("x\r", nil, []string{"x"}); len(hist) != 1 {
		t.Errorf("duplicate consecutive entries are not repeated: %v", hist)
	}
	if _, _, hist, _ := run("  \r", nil, nil); len(hist) != 0 {
		t.Errorf("blank lines are not remembered: %v", hist)
	}

	// Tab: unique candidate completes (with a space), common prefix extends, second Tab lists.
	one := func(l []rune, p int) ([]string, int) { return []string{"history"}, 0 }
	if line, _, _, _ := run("hi\t\r", one, nil); line != "history " {
		t.Errorf("unique completion: %q", line)
	}
	dir := func(l []rune, p int) ([]string, int) { return []string{"docs/"}, 3 }
	if line, _, _, _ := run("cd d\t\r", dir, nil); line != "cd docs/" {
		t.Errorf("a folder completes without a trailing space: %q", line)
	}
	many := func(l []rune, p int) ([]string, int) { return []string{"snap", "snaps", "snapshot"}, 0 }
	line, out, _, _ := run("s\t\t\r", many, nil)
	if line != "snap" || !strings.Contains(out, "snaps") || !strings.Contains(out, "snapshot") {
		t.Errorf("common prefix then list: %q\n%q", line, out)
	}
	none := func(l []rune, p int) ([]string, int) { return nil, 0 }
	if line, out, _, _ := run("zz\t\r", none, nil); line != "zz" || !strings.Contains(out, "\a") {
		t.Errorf("no candidates rings the bell: %q %q", line, out)
	}
	// Escape characters in the middle of a line complete only up to the cursor.
	mid := func(l []rune, p int) ([]string, int) {
		if string(l[:p]) != "c" {
			t.Errorf("completion saw %q", string(l[:p]))
		}
		return []string{"cat"}, 0
	}
	if line, _, _, _ := run("cx\x1b[D\t\r", mid, nil); line != "cat x" {
		t.Errorf("mid-line completion: %q", line)
	}
}

func TestShellInteractiveUsesEditorAndRawModeAroundEachLine(t *testing.T) {
	h, _ := memHarness(t)
	h.app.IsTTY = true
	raw, restored := 0, 0
	h.app.Raw = func(io.Reader) (func() func(), bool) {
		return func() func() { raw++; return func() { restored++ } }, true
	}
	// "cd d<Tab>" completes the folder, Ctrl-C abandons a line, Up recalls, Ctrl-D leaves.
	h.app.In = strings.NewReader("cd d\t\rabc\x03pwd\r\x1b[A\r\x04")
	if code := h.run("shell"); code != ExitOK {
		t.Fatalf("exit %d: %s", code, h.err.String())
	}
	out := h.out.String()
	for _, want := range []string{"strata shell:", "s-new", "cd docs/", "^C"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %q", want, out)
		}
	}
	if strings.Count(out, "snapshot s-new") < 2 { // pwd twice: typed, then recalled from history
		t.Errorf("pwd twice expected: %q", out)
	}
	if raw == 0 || raw != restored {
		t.Errorf("raw mode must be restored after every line: %d on, %d restored", raw, restored)
	}
	// A terminal that cannot go raw falls back to reading plain lines.
	h2, _ := memHarness(t)
	h2.app.IsTTY = true
	h2.app.Raw = func(io.Reader) (func() func(), bool) { return nil, false }
	h2.app.In = strings.NewReader("pwd\n")
	if code := h2.run("shell"); code != ExitOK || strings.Contains(h2.out.String(), "strata shell:") || !strings.Contains(h2.out.String(), "snapshot s-new") {
		t.Errorf("fallback: %d %q", code, h2.out.String())
	}
}

func TestCompletionHonoursQuotesAndDropsHostileNames(t *testing.T) {
	h, _ := memHarness(t)
	b, _ := h.app.Open(Settings{}, nil)
	snaps, _ := b.Snapshots(t.Context())
	s := &shell{a: h.app, b: b, snap: snaps[2], cwd: "docs"} // s-old holds "it's $x.txt"
	comp := func(line string) ([]string, int) { return s.complete([]rune(line), len([]rune(line))) }
	if got, start := comp(`cat "it`); !reflect.DeepEqual(got, []string{`"it's $x.txt"`}) || start != 4 {
		t.Errorf("double-quoted: %q @%d", got, start)
	}
	if got, _ := comp(`cat 'it`); len(got) != 0 {
		t.Errorf("a name holding ' cannot live inside single quotes: %q", got)
	}
	s.snap = snaps[0]
	if got, _ := comp(`cat 'ke`); !reflect.DeepEqual(got, []string{"'keep.txt'"}) {
		t.Errorf("single-quoted: %q", got)
	}
	// Completing inside quotes yields a line that tokenizes back to the real name.
	for _, in := range []string{`cat 'ke`, `cat "ke`} {
		got, start := comp(in)
		if len(got) != 1 {
			t.Fatalf("%q: %q", in, got)
		}
		words, err := tokenize(string([]rune(in)[:start]) + got[0])
		if err != nil || len(words) != 2 || words[1] != "keep.txt" {
			t.Errorf("%q completes to %q which reads back as %q (%v)", in, got[0], words, err)
		}
	}
	if got, _ := comp(`cat "su`); !reflect.DeepEqual(got, []string{`"sub/`}) {
		t.Errorf("a folder keeps the quote open: %q", got)
	}
	// Hostile names never reach the candidate list.
	if got, _ := comp("cat b"); len(got) != 0 {
		t.Errorf("control characters must not be offered: %q", got)
	}
	if got := sanitizeName("a\u009bb\x1bc"); got != "a?b?c" {
		t.Errorf("C1 controls must be neutralized: %q", got)
	}
	// Snapshot names with spaces complete against the unescaped prefix.
	if start, q, raw := wordAt(`cat "my f`); start != 4 || q != '"' || raw != "my f" {
		t.Errorf("wordAt: %d %q %q", start, q, raw)
	}
	if start, q, raw := wordAt(`cat my\ f`); start != 4 || q != 0 || raw != "my f" {
		t.Errorf("wordAt escape: %d %q %q", start, q, raw)
	}
}

func TestScriptStatusAndEditorWrapping(t *testing.T) {
	out, errs, code := shellRun(t, "ls docs\ncat nope\n")
	if code != ExitNotFound || !strings.Contains(out, "keep.txt") || errs == "" {
		t.Errorf("script exit status: %d\n%s\n%s", code, out, errs)
	}
	if _, _, code := shellRun(t, "ls docs\n"); code != ExitOK {
		t.Errorf("clean script: %d", code)
	}
	// Wide characters and wrapped lines: the cursor lands where the text ends.
	var buf bytes.Buffer
	e := &lineEditor{out: &buf, prompt: "> ", promptWidth: 2, cols: 10}
	e.redraw([]rune("日本語日本語"), 2) // 2 + 12 columns over a 10-column terminal: two rows, cursor on the first
	if !strings.Contains(buf.String(), "\x1b[1A") || !strings.Contains(buf.String(), "\x1b[6C") {
		t.Errorf("a line wider than the terminal needs row movement: %q", buf.String())
	}
	if runeWidth('日') != 2 || runeWidth('a') != 1 || runeWidth(0x0301) != 0 {
		t.Error("rune widths")
	}
	// A line that exactly fills the row wraps explicitly.
	buf.Reset()
	e = &lineEditor{out: &buf, prompt: "> ", promptWidth: 2, cols: 10}
	e.redraw([]rune("12345678"), 8)
	if !strings.Contains(buf.String(), " \r") {
		t.Errorf("exact fill: %q", buf.String())
	}
}
