// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cforqol/strata/internal/core"
)

// SchemaVersion is the version of every machine-readable document (plan 7.4:
// versioned from day one). Additive changes keep the number; any removal or
// meaning change increments it. See docs/json-output.md.
const SchemaVersion = 1

// style decides how human output is dressed.
type style struct {
	color bool
	width int // terminal columns; 0 means unlimited (output is not a terminal)
}

// style honors the standard conventions: NO_COLOR disables colour,
// CLICOLOR_FORCE forces it, colour is suppressed when output is not a
// terminal or TERM is dumb; width comes from COLUMNS (default 80) only on a terminal.
func (a *App) style() style {
	var st style
	force := a.Getenv("CLICOLOR_FORCE")
	if a.IsTTY || (force != "" && force != "0") {
		st.color = a.Getenv("NO_COLOR") == "" && a.Getenv("TERM") != "dumb"
	}
	if a.IsTTY {
		st.width = 80
		var n int
		if _, err := fmt.Sscanf(a.Getenv("COLUMNS"), "%d", &n); err == nil && n >= 20 && n <= 1000 {
			st.width = n
		}
	}
	return st
}

func (s style) paint(code, text string) string {
	if !s.color || text == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

// truncate shortens text to at most width runes, ending in an ellipsis.
func truncate(text string, width int) string {
	if width <= 0 || utf8.RuneCountInString(text) <= width {
		return text
	}
	if width == 1 {
		return "…"
	}
	r := []rune(text)
	return string(r[:width-1]) + "…"
}

// sanitizeText neutralises terminal control characters like sanitizeName but
// keeps line breaks and tabs, for messages that may span lines.
func sanitizeText(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		return sanitizeRune(r)
	}, s)
}

func sanitizeRune(r rune) rune {
	if r < 0x20 || (r >= 0x7f && r <= 0x9f) || r == utf8.RuneError || unicode.Is(unicode.Cf, r) {
		return '?'
	}
	return r
}

// sanitizeName keeps hostile names from corrupting terminal output.
func sanitizeName(s string) string { return strings.Map(sanitizeRune, s) }

func (a *App) loc() *time.Location {
	if a.Loc != nil {
		return a.Loc
	}
	return time.Local
}

// stamp formats an instant in the user's local zone (plan 6 timezone rule).
func (a *App) stamp(t time.Time) string { return t.In(a.loc()).Format("2006-01-02 15:04:05 MST") }

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 5; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// contextLine states which point in time the user is looking at (plan 6).
func (a *App) contextLine(st style, sn core.Snapshot, path string) string {
	where := "/" + path
	return st.paint("2", fmt.Sprintf("snapshot %s  %s (%s)  %s", sanitizeName(sn.Name), a.stamp(sn.Time), age(a.Now().Sub(sn.Time)), sanitizeName(where)))
}

// emitJSON writes one machine-readable document: an object with
// schema_version and command followed by the command's own fields.
func (a *App) emitJSON(command string, fields map[string]any) int {
	doc := map[string]any{"schema_version": SchemaVersion, "command": command}
	for k, v := range fields {
		doc[k] = v
	}
	enc := json.NewEncoder(a.Out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		a.fail(err)
		return ExitRepo
	}
	return ExitOK
}

type jsonSnapshot struct {
	Name string `json:"name"`
	ID   string `json:"id"`
	Time string `json:"time"` // RFC 3339, UTC
}

func jsonSnap(s core.Snapshot) jsonSnapshot {
	return jsonSnapshot{Name: s.Name, ID: s.ID, Time: s.Time.UTC().Format(time.RFC3339)}
}

type jsonNode struct {
	Path        string `json:"path"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Size        int64  `json:"size"`
	MTime       string `json:"mtime,omitempty"` // RFC 3339, UTC; absent for implicit directories
	Mode        string `json:"mode,omitempty"`
	User        string `json:"user,omitempty"`
	Group       string `json:"group,omitempty"`
	LinkTarget  string `json:"link_target,omitempty"`
	HardlinkOf  string `json:"hardlink_of,omitempty"`
	Implicit    bool   `json:"implicit,omitempty"`
	Depth       int    `json:"depth,omitempty"` // tree listings only
	InvalidUTF8 bool   `json:"invalid_utf8,omitempty"`
}

func jsonOfNode(n core.Node, depth int) jsonNode {
	j := jsonNode{Path: n.Path, Name: n.Name, Kind: string(n.Kind), Size: n.Size, Mode: n.Mode, User: n.User, Group: n.Group,
		LinkTarget: n.LinkTarget, HardlinkOf: n.HardlinkOf, Implicit: n.Implicit, Depth: depth,
		InvalidUTF8: !utf8.ValidString(n.Path) || !utf8.ValidString(n.LinkTarget)}
	if !n.MTime.IsZero() {
		j.MTime = n.MTime.UTC().Format(time.RFC3339)
	}
	return j
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }
