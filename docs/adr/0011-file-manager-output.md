<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# 11. File-manager commands, output conventions and teaching errors

Status: accepted

- **Context line.** Every human listing starts with `snapshot NAME  <local time> (<age>)  /path`
  (plan 6: the user must never be unsure which point in time is shown). Time is shown in the local
  zone; JSON stays UTC.
- **Formats.** Short (one name per line, `/` after directories, `@` after symlinks), long `-l`
  (mode, exact size or `-H` human size, local time, name; symlinks `-> target`, further hardlinks
  `=> first link`), tree `-t [-L depth]` (default depth 3) and `--json`.
- **Colour and width.** Colour only on a terminal, never with `NO_COLOR` or `TERM=dumb`;
  `CLICOLOR_FORCE` forces it. Width comes from `COLUMNS` (default 80) on a terminal only; long
  names are truncated with an ellipsis. No terminal-size ioctl is used to avoid a dependency.
- **Names are sanitized** in human output (control characters shown as `?`); JSON carries exact names.
- **Tree and versions in the core contract.** `Subtree` (one borg walk, bounded to 200000 nodes)
  and `Versions` (per-snapshot probes, four at a time) are core operations so the index can later
  serve them instantly.
- **Teaching errors (plan 7.5)** are produced by the frontend for `ls`, `cat`, `get`, `open`: the
  searched snapshot, earlier (and later) snapshots containing the path with size and time, and the
  exact shell-quoted command (`strata get -s @=NAME PATH DEST`). The direct core probes the 40
  newest snapshots and says when older ones were not searched.
- **`get`** copies a file or folder out via `borg extract` in a fresh temporary directory beside
  the destination and renames it into place. It never overwrites an existing path (no force flag)
  and leaves nothing behind on failure. `open` restores into a per-user temporary directory, hands
  the path to `xdg-open` as a single argument, and prunes copies older than 24 hours.
- **Hardlinks (ticket 46, fixed in 0.2.0).** Borg stores content only with the first link; further links appear as
  regular files of size 0 with a `source`. The adapter records `HardlinkOf`; `Open` follows it
  (extracting a further link alone silently yields nothing). `get` works because borg handles
  link partners. Listed sizes of further links stay 0 and are marked `=>`.
- **JSON** is versioned from day one; see `docs/json-output.md`.
- **Unconfigured home screen (plan 7.6)** explains the situation, prints the setup command and the
  zero-setup `--repo` alternative; never an error and never a stack trace.
