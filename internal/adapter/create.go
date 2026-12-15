// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// CreateOptions tunes a snapshot creation.
type CreateOptions struct {
	// OneFileSystem keeps the backup from silently absorbing mounted drives (plan 8.1).
	OneFileSystem bool
	// Compression is borg's --compression spec (for example "zstd,3"); empty uses borg's default.
	Compression string
	// Excludes are borg fnmatch patterns to leave out.
	Excludes []string
	// ExcludeIfPresent names marker files: a directory holding one is skipped (plan 8.1).
	ExcludeIfPresent []string
}

// CreateResult reports a finished snapshot.
type CreateResult struct {
	Name           string
	ID             string
	Duration       time.Duration
	Files          int64
	OriginalSize   int64
	CompressedSize int64
	DedupSize      int64
	// Warnings is true when borg finished but could not read everything
	// (exit status 1); the snapshot exists and is usable.
	Warnings bool
}

const maxCreateOutput = 4 << 20

// Create makes a new snapshot called name containing paths. Names and paths go
// to borg after "--" as plain arguments, never through a shell. It is not
// retried (not idempotent) and has no operation timeout: ctx governs it.
func (c *Client) Create(ctx context.Context, name string, paths []string, opts CreateOptions) (CreateResult, error) {
	if name == "" || strings.ContainsAny(name, "\x00/") {
		return CreateResult{}, errors.New("adapter: invalid snapshot name")
	}
	if len(paths) == 0 {
		return CreateResult{}, errors.New("adapter: nothing to back up")
	}
	for _, p := range paths {
		if p == "" || strings.ContainsRune(p, 0) {
			return CreateResult{}, errors.New("adapter: invalid path to back up")
		}
	}
	flags := []string{"--json"}
	if opts.OneFileSystem {
		flags = append(flags, "--one-file-system")
	}
	if opts.Compression != "" {
		if strings.ContainsAny(opts.Compression, "\x00\n") {
			return CreateResult{}, errors.New("adapter: invalid compression")
		}
		flags = append(flags, "--compression="+opts.Compression)
	}
	for _, e := range opts.Excludes {
		if e == "" || strings.ContainsRune(e, 0) {
			return CreateResult{}, errors.New("adapter: invalid exclude pattern")
		}
		flags = append(flags, "--exclude="+e)
	}
	for _, m := range opts.ExcludeIfPresent {
		if m == "" || strings.ContainsAny(m, "\x00/") {
			return CreateResult{}, errors.New("adapter: invalid exclusion marker")
		}
		flags = append(flags, "--exclude-if-present="+m)
	}
	s := spec{op: "create", sub: "create", flags: flags, pos: append([]string{c.cfg.Repo + "::" + name}, paths...)}
	j, err := c.begin(ctx, s, 0)
	if err != nil {
		return CreateResult{}, err
	}
	out, rerr := io.ReadAll(io.LimitReader(j.stdout(), maxCreateOutput))
	exit, err := j.finish(rerr)
	if err != nil {
		return CreateResult{}, err
	}
	res, derr := decodeCreate(out)
	if derr != nil {
		return CreateResult{}, protocolError("create", "%v", derr)
	}
	res.Warnings = exit == 1
	c.log.Info("snapshot created", "name", res.Name, "files", res.Files, "duration", res.Duration, "warnings", res.Warnings)
	return res, nil
}

func decodeCreate(b []byte) (CreateResult, error) {
	var r struct {
		Archive *struct {
			Name     string   `json:"name"`
			ID       string   `json:"id"`
			Duration *float64 `json:"duration"`
			Stats    *struct {
				NFiles         *int64 `json:"nfiles"`
				OriginalSize   *int64 `json:"original_size"`
				CompressedSize *int64 `json:"compressed_size"`
				DedupSize      *int64 `json:"deduplicated_size"`
			} `json:"stats"`
		} `json:"archive"`
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return CreateResult{}, fmt.Errorf("malformed create output: %w", err)
	}
	a := r.Archive
	if a == nil || a.Name == "" || a.ID == "" || a.Duration == nil || a.Stats == nil ||
		a.Stats.NFiles == nil || a.Stats.OriginalSize == nil || a.Stats.CompressedSize == nil || a.Stats.DedupSize == nil {
		return CreateResult{}, errors.New("create output is missing required fields")
	}
	return CreateResult{
		Name: a.Name, ID: a.ID, Duration: time.Duration(*a.Duration * float64(time.Second)),
		Files: *a.Stats.NFiles, OriginalSize: *a.Stats.OriginalSize,
		CompressedSize: *a.Stats.CompressedSize, DedupSize: *a.Stats.DedupSize,
	}, nil
}
