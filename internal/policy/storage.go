// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// SafetyPrefix starts the name of every storage snapshot taken before a purge.
// The expiry is derived from the name, so nothing else needs to be stored.
const SafetyPrefix = "strata-prepurge-"

// Storage is the snapshot-capable layer under the repository (plan 9.3, 11).
type Storage interface {
	// Snapshot creates a snapshot called name of the dataset.
	Snapshot(ctx context.Context, name string) error
	// Rollback restores the dataset exactly to the named snapshot.
	Rollback(ctx context.Context, name string) error
	// Destroy removes one snapshot.
	Destroy(ctx context.Context, name string) error
	// List returns the names of the dataset's snapshots (without the dataset).
	List(ctx context.Context) ([]string, error)
	// Space reports the free and used bytes of the dataset.
	Space(ctx context.Context) (avail, used int64, err error)
}

// CmdRunner runs argv (never a shell string) and returns its standard output.
type CmdRunner func(ctx context.Context, argv []string) ([]byte, error)

// ZFS drives a ZFS dataset, locally or through an administrator ssh target.
// Remote commands are joined by the remote shell, so every word passed to it
// is validated against a conservative alphabet first.
type ZFS struct {
	Dataset string
	// Admin is the argv prefix that reaches the host (for example
	// ["ssh", "-o", "BatchMode=yes", "--", "root@nas"]); nil runs locally.
	Admin []string
	Run   CmdRunner
}

var (
	zfsWordRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,254}$`)
	snapRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
)

func (z ZFS) cmd(args ...string) []string {
	return append(append([]string{}, z.Admin...), args...)
}

func (z ZFS) check(snap string, needSnap bool) error {
	if z.Run == nil {
		return errors.New("storage: no command runner")
	}
	if !zfsWordRe.MatchString(z.Dataset) || strings.Contains(z.Dataset, "..") {
		return fmt.Errorf("storage: dataset %q is not valid", z.Dataset)
	}
	if needSnap && !snapRe.MatchString(snap) {
		return fmt.Errorf("storage: snapshot name %q is not valid", snap)
	}
	return nil
}

func (z ZFS) exec(ctx context.Context, what string, args ...string) ([]byte, error) {
	out, err := z.Run(ctx, z.cmd(args...))
	if err != nil {
		return nil, fmt.Errorf("storage: %s: %w", what, err)
	}
	return out, nil
}

// Snapshot implements Storage.
func (z ZFS) Snapshot(ctx context.Context, name string) error {
	if err := z.check(name, true); err != nil {
		return err
	}
	_, err := z.exec(ctx, "snapshot "+name, "zfs", "snapshot", z.Dataset+"@"+name)
	return err
}

// Rollback implements Storage. -r discards snapshots newer than name, which is
// what restoring the dataset exactly means.
func (z ZFS) Rollback(ctx context.Context, name string) error {
	if err := z.check(name, true); err != nil {
		return err
	}
	_, err := z.exec(ctx, "rollback to "+name, "zfs", "rollback", "-r", z.Dataset+"@"+name)
	return err
}

// Destroy implements Storage.
func (z ZFS) Destroy(ctx context.Context, name string) error {
	if err := z.check(name, true); err != nil {
		return err
	}
	_, err := z.exec(ctx, "destroy "+name, "zfs", "destroy", z.Dataset+"@"+name)
	return err
}

// List implements Storage.
func (z ZFS) List(ctx context.Context) ([]string, error) {
	if err := z.check("", false); err != nil {
		return nil, err
	}
	out, err := z.exec(ctx, "list snapshots", "zfs", "list", "-H", "-t", "snapshot", "-o", "name", "-d", "1", z.Dataset)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, l := range strings.Split(string(out), "\n") {
		if ds, snap, ok := strings.Cut(strings.TrimSpace(l), "@"); ok && ds == z.Dataset {
			names = append(names, snap)
		}
	}
	return names, nil
}

// Space implements Storage.
func (z ZFS) Space(ctx context.Context) (int64, int64, error) {
	if err := z.check("", false); err != nil {
		return 0, 0, err
	}
	out, err := z.exec(ctx, "measure space", "zfs", "list", "-Hp", "-o", "avail,used", z.Dataset)
	if err != nil {
		return 0, 0, err
	}
	f := strings.Fields(string(out))
	if len(f) != 2 {
		return 0, 0, fmt.Errorf("storage: unexpected space output %q", Excerpt(string(out)))
	}
	avail, e1 := strconv.ParseInt(f[0], 10, 64)
	used, e2 := strconv.ParseInt(f[1], 10, 64)
	if e1 != nil || e2 != nil || avail < 0 || used < 0 {
		return 0, 0, fmt.Errorf("storage: unexpected space output %q", Excerpt(string(out)))
	}
	return avail, used, nil
}
