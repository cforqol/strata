// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// runLong is run without the operation timeout: prune, compact and checks of a
// large repository legitimately take hours, and the caller's context (Ctrl-C,
// shutdown) governs them.
func (c *Client) runLong(ctx context.Context, s spec, consume func(io.Reader) error) error {
	j, err := c.begin(ctx, s, 0)
	if err != nil {
		return err
	}
	cerr := consume(j.stdout())
	_, err = j.finish(cerr)
	return err
}

// PruneOptions selects which snapshots of a job to keep (plan 8.4). Zero
// counts mean "no rule for this unit"; at least one must be set.
type PruneOptions struct {
	// Prefix limits pruning to snapshots whose name starts with it, so one
	// job's retention never touches another job's snapshots.
	Prefix string
	// TimestampSuffix restricts the match to Prefix followed by a strata
	// timestamp (YYYYMMDDTHHMMSSZ), so a job "home" can never match the
	// snapshots of a job called "home-2".
	TimestampSuffix                        bool
	Hourly, Daily, Weekly, Monthly, Yearly int
}

// globEscape makes s match literally in borg's fnmatch-style archive globs.
func globEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '*', '?', '[':
			b.WriteString("[" + string(r) + "]")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Prune deletes the job's snapshots that fall outside the retention rules. It
// does not return space to the repository; Compact does (borg 1.2).
func (c *Client) Prune(ctx context.Context, o PruneOptions) error {
	var flags []string
	any := false
	for _, k := range []struct {
		name string
		n    int
	}{{"hourly", o.Hourly}, {"daily", o.Daily}, {"weekly", o.Weekly}, {"monthly", o.Monthly}, {"yearly", o.Yearly}} {
		if k.n < 0 {
			return fmt.Errorf("adapter: negative retention for %s", k.name)
		}
		if k.n > 0 {
			any = true
			flags = append(flags, "--keep-"+k.name+"="+strconv.Itoa(k.n))
		}
	}
	if !any {
		return errors.New("adapter: refusing to prune without a retention rule (it would keep nothing)")
	}
	if strings.ContainsRune(o.Prefix, 0) {
		return errors.New("adapter: invalid prefix")
	}
	if o.Prefix != "" {
		tail := "*"
		if o.TimestampSuffix {
			tail = strings.Repeat("[0-9]", 8) + "T" + strings.Repeat("[0-9]", 6) + "Z"
		}
		flags = append(flags, "--glob-archives="+globEscape(o.Prefix)+tail)
	}
	return c.runLong(ctx, spec{op: "prune", sub: "prune", flags: flags, pos: []string{c.cfg.Repo}}, drain)
}

// Compact reclaims the space freed by pruning (plan 8.2 stage 6).
func (c *Client) Compact(ctx context.Context) error {
	return c.runLong(ctx, spec{op: "compact", sub: "compact", pos: []string{c.cfg.Repo}}, drain)
}

// CheckRepository is the fast structural check (no data verification) that
// runs after every backup (plan 8.2 stage 7, plan 16).
func (c *Client) CheckRepository(ctx context.Context) error {
	return c.runLong(ctx, spec{op: "check", sub: "check", flags: []string{"--repository-only"}, pos: []string{c.cfg.Repo}}, drain)
}

// CheckFull verifies the repository and reads every chunk (borg check
// --verify-data): the monthly bit-rot check of plan 16. It can take hours.
func (c *Client) CheckFull(ctx context.Context) error {
	return c.runLong(ctx, spec{op: "check", sub: "check", flags: []string{"--verify-data"}, pos: []string{c.cfg.Repo}}, drain)
}

// DeleteArchive removes one snapshot (used to discard partial snapshots).
func (c *Client) DeleteArchive(ctx context.Context, name string) error {
	if name == "" || strings.ContainsAny(name, "\x00/") {
		return errors.New("adapter: invalid snapshot name")
	}
	return c.run(ctx, spec{op: "delete", sub: "delete", pos: []string{c.cfg.Repo + "::" + name}}, drain)
}
