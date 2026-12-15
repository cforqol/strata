// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
)

// Extract streams the content of one archive path to the returned reader
// without buffering it (plan 19: very large single file). The path is passed
// as a "pp:" prefix after "--", never interpreted by a shell or as a pattern.
//
// The caller must verify that path is a regular file first: borg treats the
// prefix as a subtree and silently succeeds with no output when nothing
// matches. Reading to EOF reports borg's failure (typed) instead of io.EOF if
// borg exited with an error, so a truncated stream is never mistaken for a
// complete one. Close before EOF stops borg (SIGTERM, so it releases its lock).
// No operation timeout applies; ctx governs the stream's lifetime.
func (c *Client) Extract(ctx context.Context, archive, path string) (io.ReadCloser, error) {
	if archive == "" || strings.ContainsRune(archive, 0) || path == "" || strings.ContainsRune(path, 0) {
		return nil, errors.New("adapter: invalid archive or path")
	}
	path = cleanPath(path)
	s := spec{op: "extract", sub: "extract", flags: []string{"--stdout"},
		pos: []string{c.cfg.Repo + "::" + archive, "pp:" + path}}
	j, err := c.begin(ctx, s, 0)
	if err != nil {
		return nil, err
	}
	return &stream{j: j}, nil
}

type stream struct {
	mu   sync.Mutex
	j    *job
	done bool
	err  error // sticky terminal result (io.EOF on success)
}

func (s *stream) Read(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return 0, s.err
	}
	n, err := s.j.stdout().Read(p)
	switch {
	case err == nil:
		return n, nil
	case errors.Is(err, io.EOF):
		_, ferr := s.j.finish(nil)
		s.done = true
		if ferr != nil {
			s.err = ferr
		} else {
			s.err = io.EOF
		}
	default:
		_, ferr := s.j.finish(err)
		s.done = true
		s.err = ferr
	}
	return n, s.err
}

// Close stops borg if the stream was not read to the end. It is idempotent
// and returns nil when the stream was abandoned deliberately.
func (s *stream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return nil
	}
	s.done = true
	s.err = io.ErrClosedPipe
	_, _ = s.j.finish(io.ErrClosedPipe)
	return nil
}
