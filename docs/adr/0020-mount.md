<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# 20. Mount

Status: accepted

Plan 7.1 (the third tier after the shell, ADR 0015). `strata mount [-s SEL | --all] DIR` and
`strata unmount DIR` (alias `umount`), shipped in 1.0.0.

- **FUSE through borg.** strata does not implement a filesystem. The adapter runs `borg mount` and
  `borg umount` with explicit argv (positional arguments after `--`, ADR 0004). One snapshot is mounted
  as `REPO::NAME`; `--all` mounts the bare repository, one folder per snapshot. Selectors (ADR 0008)
  resolve to the snapshot name first, so `-s @~3d` works. `-s` and `--all` are mutually exclusive.
- **Read-only.** Borg mounts read-only unless asked otherwise; strata passes no write option, so a
  mount cannot change history. Option-looking, empty or NUL mount points, and snapshot names containing
  a slash or NUL, are rejected before borg runs.
- **Existing empty folder.** The mount point must already exist, be a folder and be empty. strata never
  creates it and never mounts over files, so a typo cannot hide data.
- **Run-lock interaction.** A mount holds the repository, so a run may wait for it or fail on the
  repository lock. `run` warns before starting when a borg mount is active (seen in the kernel mount
  table, both spellings). `purge` and `forget` refuse while anything is mounted and re-check after taking
  the run lock, because a mount may appear while waiting for it (ADR 0018). Unmount before changing
  history and when done.
- **Linux only.** Mount detection reads the kernel mount table and borg needs FUSE. Other platforms
  report that the backend cannot mount.
- **Machine output.** `mount` reports `mountpoint`, `snapshot` and `all`; `unmount` reports
  `mountpoint` (docs/json-output.md).
