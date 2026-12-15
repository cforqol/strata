// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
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
	history     []string
	complete    completeFunc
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

// readLine reads one line. io.EOF means Ctrl-D on an empty line.
func (e *lineEditor) readLine() (string, error) {
	var line []rune
	pos := 0
	histIdx := len(e.history)
	var saved string
	tabbed := false
	redraw := func() {
		_, _ = fmt.Fprintf(e.out, "\r%s%s\x1b[K", e.prompt, string(line))
		if back := len(line) - pos; back > 0 {
			_, _ = fmt.Fprintf(e.out, "\x1b[%dD", back)
		}
	}
	redraw()
	for {
		r, _, err := e.in.ReadRune()
		if err != nil {
			if len(line) > 0 {
				_, _ = fmt.Fprint(e.out, "\r\n")
				return string(line), nil
			}
			return "", err
		}
		if r != keyTab {
			tabbed = false
		}
		switch {
		case r == keyEnter || r == keyNL:
			_, _ = fmt.Fprint(e.out, "\r\n")
			s := string(line)
			if strings.TrimSpace(s) != "" && (len(e.history) == 0 || e.history[len(e.history)-1] != s) {
				e.history = append(e.history, s)
			}
			return s, nil
		case r == keyCtrlC:
			_, _ = fmt.Fprint(e.out, "^C\r\n")
			return "", errInterrupt
		case r == keyCtrlD:
			if len(line) == 0 {
				_, _ = fmt.Fprint(e.out, "\r\n")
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
			var rd bool
			line, pos, tabbed, rd = e.tab(line, pos, tabbed)
			if rd {
				redraw()
			}
		case r >= 0x20 && r != utf8.RuneError:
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
// extend to their common prefix, and a second Tab lists them.
func (e *lineEditor) tab(line []rune, pos int, again bool) (newLine []rune, newPos int, tabbed, redraw bool) {
	if e.complete == nil {
		return line, pos, false, false
	}
	cands, start := e.complete(line, pos)
	if len(cands) == 0 {
		_, _ = fmt.Fprint(e.out, "\a")
		return line, pos, false, false
	}
	typed := string(line[start:pos])
	insert := commonPrefix(cands)
	if len(cands) == 1 && !strings.HasSuffix(insert, "/") {
		insert += " "
	}
	if len([]rune(insert)) > len([]rune(typed)) {
		line, pos = splice(line, start, pos, []rune(insert)), start+len([]rune(insert))
		return line, pos, len(cands) > 1, true
	}
	if again && len(cands) > 1 {
		sort.Strings(cands)
		_, _ = fmt.Fprint(e.out, "\r\n")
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
		return line, pos, false, true
	}
	_, _ = fmt.Fprint(e.out, "\a")
	return line, pos, len(cands) > 1, false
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
