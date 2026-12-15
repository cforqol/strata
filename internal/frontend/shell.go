// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"

	"github.com/cforqol/strata/internal/core"
)

const shellHelp = `Navigation
  pwd                      where you are (snapshot and folder)
  cd [PATH]                change folder (cd - goes back, cd .. up, no argument: the top)
  ls [-l] [-H] [-t [-L N]] [PATH]   list a folder
  snap [SEL]               show or switch the snapshot (@latest, @2024-11-20, @~3d, a name)
  older, newer             step to the previous or next snapshot
  snaps                    list the snapshots

Retrieval
  cat PATH                 print a file
  get PATH DEST            copy a file or folder out (never overwrites)
  open PATH                open a file with the desktop handler
  find [filters] QUERY     search names in every snapshot
  history PATH             every version of a path

  help                     this text
  exit                     leave (Ctrl-D too)

Tab completes commands, folders, files and snapshots. Paths may be relative to the current folder.
`

// shell is the interactive session (plan 7.2 tier 1): a current snapshot and
// folder that persist between commands, built on the same operations as the
// discrete commands.
type shell struct {
	a    *App
	b    Backend
	snap core.Snapshot
	cwd  string // normalized, "" is the top
	prev string
}

// tokenize splits a command line the way a user expects: whitespace
// separates words, single quotes are literal, double quotes and backslashes
// escape. There is no expansion of any kind.
func tokenize(line string) ([]string, error) {
	var out []string
	var cur strings.Builder
	in := false
	rs := []rune(line)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch r {
		case '\\':
			if i+1 >= len(rs) {
				return nil, errors.New("a trailing backslash escapes nothing")
			}
			i++
			cur.WriteRune(rs[i])
			in = true
		case '\'':
			j := i + 1
			for j < len(rs) && rs[j] != '\'' {
				j++
			}
			if j >= len(rs) {
				return nil, errors.New("unterminated '")
			}
			cur.WriteString(string(rs[i+1 : j]))
			i, in = j, true
		case '"':
			j := i + 1
			for j < len(rs) && rs[j] != '"' {
				if rs[j] == '\\' && j+1 < len(rs) {
					j++
				}
				cur.WriteRune(rs[j])
				j++
			}
			if j >= len(rs) {
				return nil, errors.New(`unterminated "`)
			}
			i, in = j, true
		case ' ', '\t':
			if in {
				out = append(out, cur.String())
				cur.Reset()
				in = false
			}
		default:
			cur.WriteRune(r)
			in = true
		}
	}
	if in {
		out = append(out, cur.String())
	}
	return out, nil
}

// join resolves p against dir lexically: ".." never climbs above the top.
func join(dir, p string) string {
	if strings.HasPrefix(p, "/") {
		dir = ""
	}
	var parts []string
	if dir != "" {
		parts = strings.Split(dir, "/")
	}
	for _, c := range strings.Split(p, "/") {
		switch c {
		case "", ".":
		case "..":
			if len(parts) > 0 {
				parts = parts[:len(parts)-1]
			}
		default:
			parts = append(parts, c)
		}
	}
	return strings.Join(parts, "/")
}

// location is "/docs/sub" for display.
func location(p string) string { return "/" + p }

// promptText returns the prompt and its visible width: the time coordinate
// (snapshot, instant, age) and the location, always on screen (plan 7.2).
func (s *shell) promptText(st style) (string, int) {
	plain := fmt.Sprintf("strata [%s  %s, %s] %s> ", sanitizeName(s.snap.Name), s.a.stamp(s.snap.Time),
		age(s.a.Now().Sub(s.snap.Time)), sanitizeName(location(s.cwd)))
	width := len([]rune(plain))
	if !st.color {
		return plain, width
	}
	colored := fmt.Sprintf("%s [%s  %s, %s] %s> ", st.paint("1", "strata"), st.paint("36", sanitizeName(s.snap.Name)), s.a.stamp(s.snap.Time),
		age(s.a.Now().Sub(s.snap.Time)), st.paint("33", sanitizeName(location(s.cwd))))
	return colored, width
}

// shellCmd is `strata shell`.
func (a *App) shellCmd(ctx context.Context, b Backend, args []string) int {
	if len(args) != 0 || a.json {
		_, _ = fmt.Fprintln(a.Err, "usage: strata shell   (interactive; --json does not apply)")
		return ExitConfig
	}
	snap, err := core.SelectSnapshot(ctx, b, "", a.selectorEnv())
	if err != nil {
		return a.failCode(err)
	}
	s := &shell{a: a, b: b, snap: snap}
	in := a.In
	if in == nil {
		in = strings.NewReader("")
	}
	if a.IsTTY && a.Raw != nil {
		if restore, ok := a.Raw(in); ok {
			return s.interactive(ctx, in, restore)
		}
	}
	return s.script(ctx, in)
}

// script runs commands read line by line from a pipe or file: no prompt, no
// editing, and the same dispatch.
func (s *shell) script(ctx context.Context, in io.Reader) int {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if ctx.Err() != nil {
			return ExitInterrupted
		}
		if s.exec(ctx, sc.Text()) {
			break
		}
	}
	return ExitOK
}

// interactive runs the editor on a terminal. Raw mode is on only while a line
// is being edited, so command output keeps ordinary newline handling.
func (s *shell) interactive(ctx context.Context, in io.Reader, rawOn func() (restore func())) int {
	ed := &lineEditor{in: bufio.NewReader(in), out: s.a.Out, complete: s.complete}
	_, _ = fmt.Fprintln(s.a.Out, "strata shell: type help for commands, Tab to complete, Ctrl-D to leave.")
	for {
		if ctx.Err() != nil {
			return ExitInterrupted
		}
		ed.prompt, ed.promptWidth = s.promptText(s.a.style())
		restore := rawOn()
		line, err := ed.readLine()
		restore()
		switch {
		case errors.Is(err, io.EOF):
			return ExitOK
		case errors.Is(err, errInterrupt):
			continue
		case err != nil:
			return s.a.failCode(err)
		}
		if s.exec(ctx, line) {
			return ExitOK
		}
	}
}

// exec runs one command line and reports whether the session should end.
func (s *shell) exec(ctx context.Context, line string) (quit bool) {
	words, err := tokenize(line)
	if err != nil {
		s.a.fail(err)
		return false
	}
	if len(words) == 0 || strings.HasPrefix(words[0], "#") {
		return false
	}
	cmd, args := words[0], words[1:]
	switch cmd {
	case "exit", "quit", "q":
		return true
	case "help", "?":
		_, _ = fmt.Fprint(s.a.Out, shellHelp)
	case "pwd":
		_, _ = fmt.Fprintln(s.a.Out, s.a.contextLine(s.a.style(), s.snap, s.cwd))
	case "cd":
		s.cd(ctx, args)
	case "snap", "at":
		s.switchSnap(ctx, args)
	case "older", "newer":
		s.step(ctx, cmd == "older")
	case "snaps", "list":
		s.a.list(ctx, s.b, nil)
	case "ls":
		s.a.ls(ctx, s.b, s.rewrite(cmd, args))
	case "cat":
		s.a.cat(ctx, s.b, s.rewrite(cmd, args))
	case "get":
		s.a.get(ctx, s.b, s.rewrite(cmd, args))
	case "open":
		s.a.openCmd(ctx, s.b, s.rewrite(cmd, args))
	case "find":
		s.a.findCmd(ctx, s.b, args)
	case "history":
		s.a.historyCmd(ctx, s.b, s.rewrite(cmd, args))
	default:
		s.a.fail(fmt.Errorf("unknown command %q (try help)", cmd))
	}
	return false
}

// valueFlags are the flags that take a separate value, per command.
var valueFlags = map[string]map[string]bool{"ls": {"-L": true, "-s": true}, "cat": {"-s": true}, "get": {"-s": true}, "open": {"-s": true}}

// pathArgs says which positional arguments of a command are snapshot paths.
var pathArgs = map[string]int{"ls": 1, "cat": 1, "get": 1, "open": 1, "history": 1}

// rewrite pins the command to the shell's snapshot (unless the user chose
// one with -s) and resolves its path arguments against the current folder.
func (s *shell) rewrite(cmd string, args []string) []string {
	var out []string
	hasSel := false
	pos := 0
	for i := 0; i < len(args); i++ {
		w := args[i]
		switch {
		case w == "--":
			out = append(out, args[i:]...)
			i = len(args)
		case strings.HasPrefix(w, "-") && w != "-":
			if w == "-s" {
				hasSel = true
			}
			out = append(out, w)
			if valueFlags[cmd][w] && i+1 < len(args) {
				i++
				out = append(out, args[i])
			}
		default:
			if pos < pathArgs[cmd] {
				w = join(s.cwd, w)
			}
			pos++
			out = append(out, w)
		}
	}
	if cmd == "ls" && pos == 0 {
		out = append(out, s.cwd)
	}
	if !hasSel && cmd != "history" {
		out = append([]string{"-s", s.snap.Name}, out...)
	}
	return out
}

func (s *shell) cd(ctx context.Context, args []string) {
	if len(args) > 1 {
		s.a.fail(errors.New("usage: cd [PATH]"))
		return
	}
	target := ""
	switch {
	case len(args) == 0:
	case args[0] == "-":
		target = s.prev
	default:
		target = join(s.cwd, args[0])
	}
	n, err := s.b.Resolve(ctx, s.snap.Name, target)
	if err != nil {
		s.a.lookupFailure(ctx, s.b, s.snap, target, err)
		return
	}
	if n.Kind != core.KindDir {
		s.a.failCode(&core.PathError{Snapshot: s.snap.Name, Path: n.Path, Err: core.ErrNotDir})
		return
	}
	s.prev, s.cwd = s.cwd, n.Path
}

// switchSnap shows or changes the snapshot. The folder is kept when it exists
// in the new snapshot, otherwise the nearest existing parent is used.
func (s *shell) switchSnap(ctx context.Context, args []string) {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(s.a.Out, s.a.contextLine(s.a.style(), s.snap, s.cwd))
		return
	}
	if len(args) > 1 {
		s.a.fail(errors.New("usage: snap [SELECTOR]"))
		return
	}
	sn, err := core.SelectSnapshot(ctx, s.b, args[0], s.a.selectorEnv())
	if err != nil {
		s.a.failCode(err)
		return
	}
	s.moveTo(ctx, sn)
}

func (s *shell) moveTo(ctx context.Context, sn core.Snapshot) {
	cwd := s.cwd
	for cwd != "" {
		if n, err := s.b.Resolve(ctx, sn.Name, cwd); err == nil && n.Kind == core.KindDir {
			break
		}
		cwd = path.Dir(cwd)
		if cwd == "." {
			cwd = ""
		}
	}
	if cwd != s.cwd {
		_, _ = fmt.Fprintf(s.a.Err, "strata: %s does not exist in %s; staying at %s\n", sanitizeName(location(s.cwd)), sanitizeName(sn.Name), sanitizeName(location(cwd)))
		s.prev = s.cwd
	}
	s.snap, s.cwd = sn, cwd
	_, _ = fmt.Fprintln(s.a.Out, s.a.contextLine(s.a.style(), s.snap, s.cwd))
}

// step moves to the neighbouring snapshot in time.
func (s *shell) step(ctx context.Context, older bool) {
	snaps, err := s.b.Snapshots(ctx) // newest first
	if err != nil {
		s.a.failCode(err)
		return
	}
	idx := -1
	for i, sn := range snaps {
		if sn.Name == s.snap.Name {
			idx = i
		}
	}
	next := idx + 1
	if !older {
		next = idx - 1
	}
	if idx < 0 || next < 0 || next >= len(snaps) {
		what := "newest"
		if older {
			what = "oldest"
		}
		_, _ = fmt.Fprintf(s.a.Err, "strata: %s is already the %s snapshot\n", sanitizeName(s.snap.Name), what)
		return
	}
	s.moveTo(ctx, snaps[next])
}

// complete implements Tab completion for the editor.
func (s *shell) complete(line []rune, pos int) ([]string, int) {
	ctx := context.Background()
	text := string(line[:pos])
	// Find the start of the current word (unescaped space ends a word).
	start := 0
	esc := false
	for i, r := range []rune(text) {
		switch {
		case esc:
			esc = false
		case r == '\\':
			esc = true
		case r == ' ' || r == '\t':
			start = i + 1
		}
	}
	prefix := string([]rune(text)[start:])
	words, _ := tokenize(strings.TrimSpace(string([]rune(text)[:start])))
	if len(words) == 0 {
		return matches(prefix, []string{"cat", "cd", "exit", "find", "get", "help", "history", "ls", "newer", "older", "open", "pwd", "snap", "snaps"}), start
	}
	cmd := words[0]
	if strings.HasPrefix(prefix, "-") {
		return matches(prefix, flagsOf(cmd)), start
	}
	switch cmd {
	case "snap", "at":
		return s.snapshotCandidates(ctx, prefix), start
	case "cd":
		return s.pathCandidates(ctx, prefix, true), start
	case "ls", "cat", "get", "open", "history":
		// get's second argument is a local destination: nothing to complete.
		if cmd == "get" && positionals(words[1:]) >= 1 {
			return nil, start
		}
		return s.pathCandidates(ctx, prefix, false), start
	}
	return nil, start
}

func positionals(args []string) int {
	n := 0
	for _, w := range args {
		if !strings.HasPrefix(w, "-") {
			n++
		}
	}
	return n
}

func flagsOf(cmd string) []string {
	switch cmd {
	case "ls":
		return []string{"-H", "-L", "-l", "-t"}
	case "find":
		return []string{"--after", "--all-versions", "--before", "--deleted", "--job", "--latest", "--max-size", "--min-size", "--no-index", "-n", "-p"}
	}
	return nil
}

func matches(prefix string, all []string) []string {
	var out []string
	for _, c := range all {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

func (s *shell) snapshotCandidates(ctx context.Context, prefix string) []string {
	out := matches(prefix, []string{"@latest", "@~1d", "@~7d"})
	snaps, err := s.b.Snapshots(ctx)
	if err != nil {
		return out
	}
	for _, sn := range snaps {
		if strings.HasPrefix(sn.Name, prefix) {
			out = append(out, escapeWord(sn.Name))
		}
	}
	sort.Strings(out)
	return out
}

// pathCandidates completes a (possibly partial, possibly escaped) path word.
func (s *shell) pathCandidates(ctx context.Context, word string, dirsOnly bool) []string {
	raw := unescapeWord(word)
	dirPart, base := "", raw
	if i := strings.LastIndexByte(raw, '/'); i >= 0 {
		dirPart, base = raw[:i+1], raw[i+1:]
	}
	dir := join(s.cwd, dirPart)
	if strings.HasPrefix(dirPart, "/") {
		dir = join("", dirPart)
	}
	kids, err := s.b.Children(ctx, s.snap.Name, dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, k := range kids {
		if !strings.HasPrefix(k.Name, base) || (strings.HasPrefix(k.Name, ".") && !strings.HasPrefix(base, ".")) {
			continue
		}
		isDir := k.Kind == core.KindDir
		if dirsOnly && !isDir {
			continue
		}
		c := dirPart + k.Name
		if isDir {
			c += "/"
		}
		out = append(out, escapeWord(c))
	}
	sort.Strings(out)
	return out
}

// escapeWord backslash-escapes what the tokenizer would otherwise split or eat.
func escapeWord(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case ' ', '\t', '\'', '"', '\\':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func unescapeWord(s string) string {
	var b strings.Builder
	esc := false
	for _, r := range s {
		if !esc && r == '\\' {
			esc = true
			continue
		}
		esc = false
		b.WriteRune(r)
	}
	return b.String()
}
