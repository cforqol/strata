// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// NodeType is the kind of an archive entry.
type NodeType string

// Node types. Anything borg reports that is not a regular file, directory or
// symlink (hardlinks, devices, fifos) is NodeOther.
const (
	NodeFile    NodeType = "file"
	NodeDir     NodeType = "dir"
	NodeSymlink NodeType = "symlink"
	NodeOther   NodeType = "other"
)

// Entry is one validated path inside an archive.
type Entry struct {
	Path       string // slash-separated, no leading "./" or "/"; "" is the root
	Type       NodeType
	Mode       string
	User       string
	Group      string
	Size       int64
	MTime      time.Time // UTC
	LinkTarget string    // symlink target
	// HardlinkOf is the archive path of the first link when this entry is a
	// further hardlink to it; borg stores the content (and size) only once.
	HardlinkOf string
	Healthy    bool
}

// ArchiveInfo describes one snapshot.
type ArchiveInfo struct {
	Name string
	ID   string
	Time time.Time // UTC
}

// RepoInfo describes the repository itself.
type RepoInfo struct {
	ID         string // stable repository id, the basis of the index fingerprint
	Location   string
	Encryption string
}

// Listing is the result of listing a repository.
type Listing struct {
	Repo     RepoInfo
	Archives []ArchiveInfo
}

// borgTime is borg's naive timestamp; the adapter forces TZ=UTC so it is UTC.
const borgTime = "2006-01-02T15:04:05.000000"

func parseBorgTime(s string) (time.Time, error) {
	t, err := time.ParseInLocation(borgTime, s, time.UTC)
	if err != nil {
		// borg omits fractional seconds when zero in some versions.
		t, err = time.ParseInLocation("2006-01-02T15:04:05", s, time.UTC)
	}
	return t, err
}

// rawEntry uses pointers so a missing field is distinguishable from zero.
type rawEntry struct {
	Type       *string `json:"type"`
	Mode       *string `json:"mode"`
	User       *string `json:"user"`
	Group      *string `json:"group"`
	Path       *string `json:"path"`
	Healthy    *bool   `json:"healthy"`
	Source     *string `json:"source"`
	LinkTarget *string `json:"linktarget"`
	Size       *int64  `json:"size"`
	MTime      *string `json:"mtime"`
}

// decodeEntry is the single validation chokepoint for `borg list --json-lines`
// records (plan 20: every parsed record is validated in one place).
func decodeEntry(line []byte) (Entry, error) {
	var r rawEntry
	if err := json.Unmarshal(line, &r); err != nil {
		return Entry{}, fmt.Errorf("malformed record: %w", err)
	}
	if r.Type == nil || len(*r.Type) != 1 {
		return Entry{}, fmt.Errorf("record has missing or invalid type")
	}
	if r.Path == nil {
		return Entry{}, fmt.Errorf("record has no path")
	}
	if strings.ContainsRune(*r.Path, 0) {
		return Entry{}, fmt.Errorf("record path contains NUL")
	}
	if r.MTime == nil {
		return Entry{}, fmt.Errorf("record %q has no mtime", *r.Path)
	}
	mt, err := parseBorgTime(*r.MTime)
	if err != nil {
		return Entry{}, fmt.Errorf("record %q has invalid mtime: %w", *r.Path, err)
	}
	e := Entry{Path: cleanPath(*r.Path), MTime: mt, Healthy: r.Healthy == nil || *r.Healthy}
	switch *r.Type {
	case "-", "h": // older borg versions report further hardlinks as "h"
		e.Type = NodeFile
	case "d":
		e.Type = NodeDir
	case "l":
		e.Type = NodeSymlink
	default:
		e.Type = NodeOther
	}
	if e.Type == NodeFile {
		if r.Size == nil || *r.Size < 0 {
			return Entry{}, fmt.Errorf("file record %q has missing or negative size", *r.Path)
		}
	}
	if r.Size != nil && *r.Size > 0 {
		e.Size = *r.Size
	}
	e.Mode, e.User, e.Group = deref(r.Mode), deref(r.User), deref(r.Group)
	e.LinkTarget = deref(r.LinkTarget)
	if src := deref(r.Source); src != "" && e.Type != NodeSymlink {
		e.HardlinkOf = cleanPath(src)
	}
	return e, nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// cleanPath normalizes a borg path: no leading "./" or "/", "." is the root.
func cleanPath(p string) string {
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimLeft(p, "/")
	if p == "." {
		return ""
	}
	return p
}

type rawListing struct {
	Archives []struct {
		Name string  `json:"name"`
		ID   string  `json:"id"`
		Time *string `json:"time"`
	} `json:"archives"`
	Encryption struct {
		Mode string `json:"mode"`
	} `json:"encryption"`
	Repository *struct {
		ID       string `json:"id"`
		Location string `json:"location"`
	} `json:"repository"`
}

// decodeListing validates the output of `borg list --json`.
func decodeListing(b []byte) (Listing, error) {
	var r rawListing
	if err := json.Unmarshal(b, &r); err != nil {
		return Listing{}, fmt.Errorf("malformed listing: %w", err)
	}
	if r.Repository == nil || r.Repository.ID == "" {
		return Listing{}, fmt.Errorf("listing has no repository id")
	}
	l := Listing{Repo: RepoInfo{ID: r.Repository.ID, Location: r.Repository.Location, Encryption: r.Encryption.Mode}}
	for _, a := range r.Archives {
		if a.Name == "" || a.ID == "" || a.Time == nil {
			return Listing{}, fmt.Errorf("archive record is missing name, id or time")
		}
		t, err := parseBorgTime(*a.Time)
		if err != nil {
			return Listing{}, fmt.Errorf("archive %q has invalid time: %w", a.Name, err)
		}
		l.Archives = append(l.Archives, ArchiveInfo{Name: a.Name, ID: a.ID, Time: t})
	}
	return l, nil
}
