// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
)

// ExtractTo restores path (a file or a whole directory) from archive into the
// existing directory destDir, so that destDir/<last component of path> holds
// the result. Borg extracts relative to its working directory, which is set to
// destDir; the parent components of path are stripped. Borg never writes
// outside the working directory, and nothing existing is overwritten by this
// layer (callers pass a fresh directory). No operation timeout applies.
//
// It returns true when borg finished with warnings (exit status 1): the
// restore is complete except for items borg could not recreate exactly.
func (c *Client) ExtractTo(ctx context.Context, archive, path, destDir string) (warnings bool, err error) {
	path = cleanPath(path)
	if archive == "" || strings.ContainsRune(archive, 0) || path == "" || strings.ContainsRune(path, 0) {
		return false, errors.New("adapter: invalid archive or path")
	}
	st, err := os.Stat(destDir)
	if err != nil || !st.IsDir() {
		return false, errors.New("adapter: destination is not an existing directory")
	}
	strip := strings.Count(path, "/")
	flags := []string{}
	if strip > 0 {
		flags = append(flags, "--strip-components", strconv.Itoa(strip))
	}
	s := spec{op: "extract-to", sub: "extract", flags: flags, dir: destDir,
		pos: []string{c.cfg.Repo + "::" + archive, "pp:" + path}}
	j, err := c.begin(ctx, s, 0)
	if err != nil {
		return false, err
	}
	rerr := drain(j.stdout())
	exit, err := j.finish(rerr)
	if err != nil {
		return false, err
	}
	return exit == 1, nil
}
