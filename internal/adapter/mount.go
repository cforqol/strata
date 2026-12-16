// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"errors"
	"strings"
)

// Mount exposes the repository (archive == "": every snapshot, one directory
// each) or one snapshot as a read-only filesystem at mountpoint, which must be
// an existing empty directory (plan 7.2). Borg daemonizes after mounting, so
// this returns once the mount is up. It needs FUSE support in borg.
func (c *Client) Mount(ctx context.Context, archive, mountpoint string) error {
	if mountpoint == "" || strings.ContainsRune(mountpoint, 0) || strings.HasPrefix(mountpoint, "-") {
		return errors.New("adapter: invalid mount point")
	}
	if strings.ContainsAny(archive, "\x00/") {
		return errors.New("adapter: invalid snapshot name")
	}
	repo := c.cfg.Repo
	if archive != "" {
		repo += "::" + archive
	}
	return c.run(ctx, spec{op: "mount", sub: "mount", pos: []string{repo, mountpoint}}, drain)
}

// Unmount removes a mount made by borg (borg umount).
func (c *Client) Unmount(ctx context.Context, mountpoint string) error {
	if mountpoint == "" || strings.ContainsRune(mountpoint, 0) || strings.HasPrefix(mountpoint, "-") {
		return errors.New("adapter: invalid mount point")
	}
	return c.run(ctx, spec{op: "umount", sub: "umount", noRepo: true, pos: []string{mountpoint}}, drain)
}
