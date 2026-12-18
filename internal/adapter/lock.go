// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// LockOwner identifies the holder of a repository lock as recorded by borg.
type LockOwner struct {
	Host      string // borg's "fqdn@node-id"
	PID       int
	TID       int
	Exclusive bool
}

// remoteRepo matches ssh-style locations ("user@host:path", "ssh://...").
var remoteRepo = regexp.MustCompile(`^([a-z][a-z0-9+.-]*://|[^/]*:)`)

func isLocalRepo(repo string) bool { return !remoteRepo.MatchString(repo) }

// Locks lists the owners recorded in a local repository's lock roster.
// Remote repositories cannot be inspected: owners are unknown, so callers
// must not clear their locks (plan 18.2: only when the owner is confirmed dead).
func (c *Client) Locks() ([]LockOwner, error) {
	if !isLocalRepo(c.cfg.Repo) {
		return nil, &Error{Kind: KindLock, Op: "locks", ExitCode: -1,
			Msg: "lock owners of a remote repository cannot be inspected"}
	}
	b, err := os.ReadFile(filepath.Join(c.cfg.Repo, "lock.roster")) // #nosec G304 -- configured repository
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, &Error{Kind: KindUnknown, Op: "locks", ExitCode: -1, Msg: sanitize(err.Error()), Err: err}
	}
	var roster struct {
		Exclusive [][3]any `json:"exclusive"`
		Shared    [][3]any `json:"shared"`
	}
	if err := json.Unmarshal(b, &roster); err != nil {
		return nil, protocolError("locks", "malformed lock roster: %v", err)
	}
	var out []LockOwner
	for _, group := range []struct {
		recs [][3]any
		excl bool
	}{{roster.Exclusive, true}, {roster.Shared, false}} {
		for _, r := range group.recs {
			host, ok1 := r[0].(string)
			pid, ok2 := r[1].(float64)
			tid, ok3 := r[2].(float64)
			if !ok1 || !ok2 || !ok3 || pid < 1 || pid > maxPID || pid != float64(int(pid)) {
				return nil, protocolError("locks", "malformed lock record")
			}
			out = append(out, LockOwner{Host: host, PID: int(pid), TID: int(tid), Exclusive: group.excl})
		}
	}
	return out, nil
}

// maxPID bounds a plausible process id (Linux allows up to 2^22).
const maxPID = 1 << 22

// sameHost requires an exact match: a lock held by box.other.org is not ours
// just because this machine is called box.
func sameHost(lockHost, local string) bool {
	h, _, _ := strings.Cut(lockHost, "@")
	return h != "" && h == local
}

// fqdnHostname is the name borg records in its lock (the fully qualified
// name), falling back to the plain host name when it cannot be resolved.
func fqdnHostname() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	h, err := os.Hostname()
	if err != nil {
		return "", err
	}
	if cname, err := net.DefaultResolver.LookupCNAME(ctx, h); err == nil {
		if c := strings.TrimSuffix(cname, "."); c != "" {
			return c, nil
		}
	}
	return h, nil
}

// ClearStaleLocks breaks the repository lock only when every recorded owner
// is on this host and its process is confirmed dead. It returns the number of
// owners cleared. A live or unverifiable owner yields a KindLock error and
// nothing is touched. PID reuse after a crash can make a dead owner look
// alive; that errs on the safe side (ADR 0004). Its only caller holds the
// local run lock, so no strata run starts between the check and break-lock.
func (c *Client) ClearStaleLocks(ctx context.Context) (int, error) {
	owners, err := c.Locks()
	if err != nil || len(owners) == 0 {
		return 0, err
	}
	host, herr := c.hostname()
	if herr != nil {
		return 0, &Error{Kind: KindLock, Op: "break-lock", ExitCode: -1, Msg: "cannot determine local host name", Err: herr}
	}
	for _, o := range owners {
		switch {
		case !sameHost(o.Host, host):
			return 0, &Error{Kind: KindLock, Op: "break-lock", ExitCode: -1,
				Msg: fmt.Sprintf("lock held by another host (%s); owner cannot be confirmed dead (this host is %q: if the lock is really ours, borg recorded a different host name, for example a short name or a BORG_HOST_ID override; clear it with borg break-lock)", sanitize(o.Host), sanitize(host))}
		case c.alive(o.PID):
			return 0, &Error{Kind: KindLock, Op: "break-lock", ExitCode: -1,
				Msg: fmt.Sprintf("lock held by running process %d", o.PID)}
		}
	}
	// A new owner may have appeared since the first read: break nothing unless
	// the roster is exactly what was verified.
	again, err := c.Locks()
	if err != nil {
		return 0, err
	}
	if len(again) != len(owners) {
		return 0, &Error{Kind: KindLock, Op: "break-lock", ExitCode: -1, Msg: "the lock changed while it was being checked; try again"}
	}
	for i := range again {
		if again[i] != owners[i] {
			return 0, &Error{Kind: KindLock, Op: "break-lock", ExitCode: -1, Msg: "the lock changed while it was being checked; try again"}
		}
	}
	s := spec{op: "break-lock", sub: "break-lock", pos: []string{c.cfg.Repo}}
	if err := c.run(ctx, s, func(r io.Reader) error { _, e := io.Copy(io.Discard, r); return e }); err != nil {
		return 0, err
	}
	c.log.Warn("cleared stale repository lock", "owners", len(owners))
	return len(owners), nil
}

// LiveLocks lists the owners that may still hold a local repository's lock:
// owners on this host whose process is alive, and owners on other hosts (which
// cannot be checked). A running backup or a `borg mount` shows up here. Remote
// repositories cannot be inspected and report nothing.
func (c *Client) LiveLocks() ([]LockOwner, error) {
	if !isLocalRepo(c.cfg.Repo) {
		return nil, nil
	}
	owners, err := c.Locks()
	if err != nil {
		return nil, err
	}
	host, herr := c.hostname()
	var live []LockOwner
	for _, o := range owners {
		if herr != nil || !sameHost(o.Host, host) || c.alive(o.PID) {
			live = append(live, o)
		}
	}
	return live, nil
}
