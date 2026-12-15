// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// errInterrupt is returned by readLine when the user pressed Ctrl-C.
var errInterrupt = errors.New("interrupted")

// completeFunc proposes replacements for line[start:pos].
type completeFunc func(line []rune, pos int) (candidates []string, start int)

// lineEditor is a small readline: editing, history and tab completion on an
// ordinary byte stream. The terminal's raw mode is the caller's business, so
// the editor can be driven by scripted input in tests.
type lineEditor struct {
	in          *bufio.Reader
	out         io.Writer
	prompt      string // may contain colour codes
	promptWidth int    // visible columns of prompt
	cols        int    // terminal width; 0 means 80
	history     []string
	complete    completeFunc

	row int // screen row (0-based, relative to the prompt's first row) the cursor is on
}

const (
	keyCtrlA = 1
	keyCtrlC = 3
	keyCtrlD = 4
	keyCtrlE = 5
	keyCtrlK = 11
	keyCtrlL = 12
	keyCtrlU = 21
	keyTab   = 9
	keyEnter = 13
	keyNL    = 10
	keyBksp  = 127
	keyBS    = 8
	keyEsc   = 27
)

// runeWidth is the number of terminal columns r occupies: 0 for combining
// marks, 2 for East Asian wide and fullwidth characters and emoji, else 1.
func runeWidth(r rune) int {
	switch {
	case r == 0 || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || r == 0x200b:
		return 0
	case r >= 0x1100 && r <= 0x115f, r >= 0x2e80 && r <= 0xa4cf, r >= 0xac00 && r <= 0xd7a3,
		r >= 0xf900 && r <= 0xfaff, r >= 0xfe30 && r <= 0xfe6f, r >= 0xff00 && r <= 0xff60,
		r >= 0xffe0 && r <= 0xffe6, r >= 0x1f300 && r <= 0x1f64f, r >= 0x1f900 && r <= 0x1f9ff,
		r >= 0x20000 && r <= 0x3fffd:
		return 2
	}
	return 1
}

func textWidth(rs []rune) int {
	w := 0
	for _, r := range rs {
		w += runeWidth(r)
	}
	return w
}

// redraw repaints the prompt and the line and puts the cursor at pos. It
// copes with lines that wrap over several terminal rows and with wide
// characters.
func (e *lineEditor) redraw(line []rune, pos int) {
	cols := e.cols
	if cols < 10 {
		cols = 80
	}
	var b strings.Builder
	if e.row > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", e.row)
	}
	b.WriteString("\r\x1b[J")
	b.WriteString(e.prompt)
	b.WriteString(string(line))
	endW := e.promptWidth + textWidth(line)
	if endW > 0 && endW%cols == 0 {
		b.WriteString(" \r") // a line that exactly fills the row must wrap explicitly
	}
	curW := e.promptWidth + textWidth(line[:pos])
	endRow, curRow, curCol := endW/cols, curW/cols, curW%cols
	if up := endRow - curRow; up > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", up)
	}
	b.WriteString("\r")
	if curCol > 0 {
		fmt.Fprintf(&b, "\x1b[%dC", curCol)
	}
	e.row = curRow
	_, _ = io.WriteString(e.out, b.String())
}

// finish moves below the edited line so output starts on a fresh row.
func (e *lineEditor) finish(line []rune, extra string) {
	e.redraw(line, len(line))
	_, _ = fmt.Fprint(e.out, extra+"\r\n")
	e.row = 0
}

// readLine reads one line. io.EOF means Ctrl-D on an empty line.
func (e *lineEditor) readLine() (string, error) {
	var line []rune
	pos := 0
	histIdx := len(e.history)
	var saved string
	tabbed := false
	e.row = 0
	redraw := func() { e.redraw(line, pos) }
	redraw()
	for {
		r, _, err := e.in.ReadRune()
		if err != nil {
			if len(line) > 0 {
				e.finish(line, "")
				return string(line), nil
			}
			return "", err
		}
		if r != keyTab {
			tabbed = false
		}
		switch {
		case r == keyEnter || r == keyNL:
			e.finish(line, "")
			s := string(line)
			if strings.TrimSpace(s) != "" && (len(e.history) == 0 || e.history[len(e.history)-1] != s) {
				e.history = append(e.history, s)
			}
			return s, nil
		case r == keyCtrlC:
			e.finish(line, "^C")
			return "", errInterrupt
		case r == keyCtrlD:
			if len(line) == 0 {
				e.finish(line, "")
				return "", io.EOF
			}
			if pos < len(line) { // delete under cursor
				line = append(line[:pos], line[pos+1:]...)
				redraw()
			}
		case r == keyBksp || r == keyBS:
			if pos > 0 {
				line = append(line[:pos-1], line[pos:]...)
				pos--
				redraw()
			}
		case r == keyCtrlA:
			pos = 0
			redraw()
		case r == keyCtrlE:
			pos = len(line)
			redraw()
		case r == keyCtrlU:
			line, pos = line[pos:], 0
			redraw()
		case r == keyCtrlK:
			line = line[:pos]
			redraw()
		case r == keyCtrlL:
			_, _ = fmt.Fprint(e.out, "\x1b[H\x1b[2J")
			e.row = 0
			redraw()
		case r == keyEsc:
			switch e.escape() {
			case "up":
				if histIdx > 0 {
					if histIdx == len(e.history) {
						saved = string(line)
					}
					histIdx--
					line = []rune(e.history[histIdx])
					pos = len(line)
					redraw()
				}
			case "down":
				if histIdx < len(e.history) {
					histIdx++
					if histIdx == len(e.history) {
						line = []rune(saved)
					} else {
						line = []rune(e.history[histIdx])
					}
					pos = len(line)
					redraw()
				}
			case "left":
				if pos > 0 {
					pos--
					redraw()
				}
			case "right":
				if pos < len(line) {
					pos++
					redraw()
				}
			case "home":
				pos = 0
				redraw()
			case "end":
				pos = len(line)
				redraw()
			case "delete":
				if pos < len(line) {
					line = append(line[:pos], line[pos+1:]...)
					redraw()
				}
			}
		case r == keyTab:
			var show []string
			line, pos, tabbed, show = e.tab(line, pos, tabbed)
			if show != nil {
				e.finish(line, "")
				e.printCandidates(show)
			}
			redraw()
		case r >= 0x20 && r != 0x7f && (r < 0x80 || r > 0x9f) && r != utf8.RuneError:
			line = append(line, 0)
			copy(line[pos+1:], line[pos:])
			line[pos] = r
			pos++
			redraw()
		}
	}
}

// escape decodes the rest of an ESC sequence.
func (e *lineEditor) escape() string {
	r, _, err := e.in.ReadRune()
	if err != nil || (r != '[' && r != 'O') {
		return ""
	}
	r, _, err = e.in.ReadRune()
	if err != nil {
		return ""
	}
	switch r {
	case 'A':
		return "up"
	case 'B':
		return "down"
	case 'C':
		return "right"
	case 'D':
		return "left"
	case 'H':
		return "home"
	case 'F':
		return "end"
	case '3':
		if t, _, err := e.in.ReadRune(); err == nil && t == '~' {
			return "delete"
		}
	case '1', '7':
		if t, _, err := e.in.ReadRune(); err == nil && t == '~' {
			return "home"
		}
	case '4', '8':
		if t, _, err := e.in.ReadRune(); err == nil && t == '~' {
			return "end"
		}
	}
	return ""
}

// tab completes at the cursor: a single candidate is inserted, several
// extend to their common prefix, and a second Tab returns them to be listed.
func (e *lineEditor) tab(line []rune, pos int, again bool) (newLine []rune, newPos int, tabbed bool, show []string) {
	if e.complete == nil {
		return line, pos, false, nil
	}
	cands, start := e.complete(line, pos)
	if len(cands) == 0 {
		_, _ = fmt.Fprint(e.out, "\a")
		return line, pos, false, nil
	}
	typed := string(line[start:pos])
	insert := commonPrefix(cands)
	if len(cands) == 1 && !strings.HasSuffix(insert, "/") {
		insert += " "
	}
	if len([]rune(insert)) > len([]rune(typed)) {
		line, pos = splice(line, start, pos, []rune(insert)), start+len([]rune(insert))
		return line, pos, len(cands) > 1, nil
	}
	if again && len(cands) > 1 {
		return line, pos, false, cands
	}
	_, _ = fmt.Fprint(e.out, "\a")
	return line, pos, len(cands) > 1, nil
}

// printCandidates lists completions in columns.
func (e *lineEditor) printCandidates(cands []string) {
	sort.Strings(cands)
	for i, c := range cands {
		if i > 0 {
			sep := "  "
			if i%4 == 0 {
				sep = "\r\n"
			}
			_, _ = fmt.Fprint(e.out, sep)
		}
		_, _ = fmt.Fprintf(e.out, "%-24s", c)
	}
	_, _ = fmt.Fprint(e.out, "\r\n")
	e.row = 0
}

func splice(line []rune, from, to int, with []rune) []rune {
	out := make([]rune, 0, len(line)-(to-from)+len(with))
	out = append(out, line[:from]...)
	out = append(out, with...)
	return append(out, line[to:]...)
}

func commonPrefix(ss []string) string {
	if len(ss) == 0 {
		return ""
	}
	p := []rune(ss[0])
	for _, s := range ss[1:] {
		r := []rune(s)
		n := 0
		for n < len(p) && n < len(r) && p[n] == r[n] {
			n++
		}
		p = p[:n]
	}
	return string(p)
}
