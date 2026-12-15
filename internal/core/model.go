// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// Kind is the type of a node.
type Kind string

// Node kinds.
const (
	KindFile    Kind = "file"
	KindDir     Kind = "dir"
	KindSymlink Kind = "symlink"
	KindOther   Kind = "other"
)

// Repository identifies the storage container (plan 4.1). The ID is stable and
// is the basis of the index fingerprint.
type Repository struct {
	ID         string
	Location   string
	Encryption string
}

// Snapshot is an immutable point-in-time capture.
type Snapshot struct {
	Name string
	ID   string
	Time time.Time // UTC
}

// NewerThan reports whether s was created after o. Borg timestamps have
// one-second resolution and the repository records no finer order, so ties
// fall back to the name (borg lists ties in name order); this is the single
// ordering used everywhere snapshots are sorted or compared.
func (s Snapshot) NewerThan(o Snapshot) bool {
	if !s.Time.Equal(o.Time) {
		return s.Time.After(o.Time)
	}
	return s.Name > o.Name
}

// Node is an entry inside a snapshot. Implicit nodes are directories that the
// archive does not record explicitly but whose descendants exist (archives
// created from explicit file arguments); they carry no mtime or mode.
type Node struct {
	Path       string // slash-separated, no leading slash; "" is the root
	Name       string // last path component; "" for the root
	Kind       Kind
	Size       int64
	MTime      time.Time
	Mode       string
	User       string
	Group      string
	LinkTarget string
	// HardlinkOf is the archive path holding the content when this file is a
	// further hardlink (borg records its size as 0); Open follows it.
	HardlinkOf string
	Implicit   bool
}

// Version pairs a node with a snapshot (plan 4.1).
type Version struct {
	Snapshot Snapshot
	Node     Node
}

// ChangeKind is how a path differs between two snapshots.
type ChangeKind string

// Change kinds.
const (
	Added    ChangeKind = "added"
	Modified ChangeKind = "modified"
	Removed  ChangeKind = "removed"
)

// Change is the difference of a path between two snapshots (plan 4.1).
type Change struct {
	Path string
	Kind ChangeKind
}

// FS is the contract every implementation of the core honors (plan 4.3): the
// direct one queries the repository each time; the indexed one (later) serves
// from a disposable index and falls through to the direct one.
type FS interface {
	// Snapshots lists all snapshots, newest first.
	Snapshots(ctx context.Context) ([]Snapshot, error)
	// Resolve returns the node at path in the named snapshot.
	Resolve(ctx context.Context, snapshot, path string) (Node, error)
	// Children returns the direct children of the directory at path, sorted by name.
	Children(ctx context.Context, snapshot, path string) ([]Node, error)
	// Subtree returns descendants to maxDepth levels, each directory followed by its contents.
	Subtree(ctx context.Context, snapshot, path string, maxDepth int) ([]Node, error)
	// Versions lists the path across the limit newest snapshots (limit <= 0: all), newest first.
	Versions(ctx context.Context, path string, limit int) (VersionList, error)
	// Open streams the content of the regular file at path without buffering it.
	// The caller must Close the stream; a read error (never io.EOF) means the
	// content is incomplete.
	Open(ctx context.Context, snapshot, path string) (io.ReadCloser, error)
}

// Sentinel errors. Adapter failures (auth, lock, unreachable...) pass through
// wrapped, so errors.Is against adapter kinds keeps working.
var (
	// ErrPathNotFound means the path does not exist in that snapshot.
	ErrPathNotFound = errors.New("path not found in snapshot")
	// ErrNotDir means a directory was required.
	ErrNotDir = errors.New("not a directory")
	// ErrNotFile means a regular file was required.
	ErrNotFile = errors.New("not a regular file")
	// ErrInvalidPath means the path is malformed (NUL byte or ".." component).
	ErrInvalidPath = errors.New("invalid path")
)

// PathError attaches the snapshot and path to a sentinel error.
type PathError struct {
	Snapshot, Path string
	Err            error
}

func (e *PathError) Error() string {
	return fmt.Sprintf("%s: %q in snapshot %q", e.Err, "/"+e.Path, e.Snapshot)
}

func (e *PathError) Unwrap() error { return e.Err }

// NormalizePath validates a user path and returns its canonical form: slash
// separated, no leading or trailing slash, "." and empty components removed,
// "" for the root. ".." components are rejected rather than resolved so a path
// can never escape the snapshot namespace.
func NormalizePath(p string) (string, error) {
	if strings.ContainsRune(p, 0) {
		return "", ErrInvalidPath
	}
	var parts []string
	for _, c := range strings.Split(p, "/") {
		switch c {
		case "", ".":
		case "..":
			return "", ErrInvalidPath
		default:
			parts = append(parts, c)
		}
	}
	return strings.Join(parts, "/"), nil
}
