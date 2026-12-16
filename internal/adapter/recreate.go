// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Recreate rewrites one snapshot without the given paths (and everything
// beneath them): the engine step of a purge (plan 9.3). Snapshot name and
// time are kept; its id changes. It is not retried, has no operation timeout
// and is not idempotent in effect on space until Compact runs.
func (c *Client) Recreate(ctx context.Context, archive string, excludePaths []string) error {
	if archive == "" || strings.ContainsAny(archive, "\x00/") {
		return errors.New("adapter: invalid snapshot name")
	}
	if len(excludePaths) == 0 {
		return errors.New("adapter: refusing to rewrite a snapshot without anything to remove")
	}
	flags := make([]string, 0, 2*len(excludePaths))
	for _, p := range excludePaths {
		p = cleanPath(p)
		if p == "" || strings.ContainsAny(p, "\x00\n") {
			return errors.New("adapter: invalid path to remove")
		}
		flags = append(flags, "--exclude", "pp:"+p)
	}
	return c.runLong(ctx, spec{op: "recreate", sub: "recreate", flags: flags, pos: []string{c.cfg.Repo + "::" + archive}}, drain)
}

// RepositoryID is the repository's stable id (what borg keys its local
// cache and security records by).
func (c *Client) RepositoryID(ctx context.Context) (string, error) {
	l, err := c.ListArchives(ctx)
	if err != nil {
		return "", err
	}
	return l.Repo.ID, nil
}

var repoIDRe = regexp.MustCompile(`^[0-9a-f]{16,128}$`)

// DropLocalCache forgets this machine's cached knowledge of the repository:
// the chunk cache directory and the manifest-time record in borg's security
// directory. It is needed after the storage layer rolled the repository back
// in time, which borg reports as "cache is newer than repository" (and even
// `borg delete --cache-only` refuses to run until it is gone). The security
// record of the repository's location and key type is kept, so borg does not
// start asking about a "relocated" repository. No repository data is touched.
func (c *Client) DropLocalCache(ctx context.Context, repoID string) error {
	if !repoIDRe.MatchString(repoID) {
		return errors.New("adapter: invalid repository id")
	}
	cache, security := c.localDirs()
	if err := os.RemoveAll(filepath.Join(cache, repoID)); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(security, repoID, "manifest-timestamp")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return ctx.Err()
}

// localDirs resolves borg's cache and security directories the way borg does,
// from the environment the client runs it with.
func (c *Client) localDirs() (cache, security string) {
	env := map[string]string{}
	for _, kv := range c.environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	home := env["HOME"]
	if base := env["BORG_BASE_DIR"]; base != "" {
		home = base
	}
	pick := func(vals ...string) string {
		for _, v := range vals {
			if v != "" {
				return v
			}
		}
		return ""
	}
	cacheRoot := pick(env["BORG_CACHE_DIR"])
	if cacheRoot == "" {
		cacheRoot = filepath.Join(pick(env["XDG_CACHE_HOME"], filepath.Join(home, ".cache")), "borg")
		if env["BORG_BASE_DIR"] != "" {
			cacheRoot = filepath.Join(home, ".cache", "borg")
		}
	}
	secRoot := pick(env["BORG_SECURITY_DIR"])
	if secRoot == "" {
		cfgRoot := pick(env["BORG_CONFIG_DIR"])
		if cfgRoot == "" {
			cfgRoot = filepath.Join(pick(env["XDG_CONFIG_HOME"], filepath.Join(home, ".config")), "borg")
			if env["BORG_BASE_DIR"] != "" {
				cfgRoot = filepath.Join(home, ".config", "borg")
			}
		}
		secRoot = filepath.Join(cfgRoot, "security")
	}
	return cacheRoot, secRoot
}
