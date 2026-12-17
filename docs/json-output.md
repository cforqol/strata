<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# Machine-readable output

Every command that produces a result accepts the global flag `--json` (before the command:
`strata --json ls docs`). Output is one JSON document on standard output; diagnostics and errors stay
on standard error and the exit code keeps its meaning. `cat` streams raw bytes and rejects `--json`;
`open` has nothing to report and rejects it too, and `shell` is interactive and rejects it as well.

## Versioning

Every document starts with `schema_version` (integer, currently **1**) and `command`.

- Adding a field or a command does not change the version: consumers must ignore unknown fields.
- Removing or renaming a field, or changing its meaning or type, increments `schema_version`.
- Timestamps are RFC 3339 in UTC (`2024-11-22T12:00:00Z`). Human output uses the local zone.
- File names are JSON strings. A name that is not valid UTF-8 is emitted with the replacement
  character and `"invalid_utf8": true` is set on that entry.

## Documents

### `list`
```json
{"schema_version": 1, "command": "list",
 "snapshots": [{"name": "s-new", "id": "…", "time": "2024-11-22T12:00:00Z"}]}
```
Snapshots are newest first.

### `ls`
```json
{"schema_version": 1, "command": "ls", "snapshot": {"name": "…", "id": "…", "time": "…"},
 "path": "docs",
 "entries": [{"path": "docs/keep.txt", "name": "keep.txt", "kind": "file", "size": 7,
              "mtime": "2024-11-20T12:00:00Z", "mode": "-rw-r--r--", "user": "u", "group": "g"}]}
```
`kind` is `file`, `dir`, `symlink` or `other`. Optional fields: `link_target` (symlinks),
`hardlink_of` (a further hardlink; borg records its size as 0), `implicit` (a directory the archive
implies but does not record; it has no `mtime` or `mode`), `depth` (only with `-t`, 1 = direct child),
`invalid_utf8`.

### `run`
`snapshot` (`name`, `id`), `files`, `original_size`, `compressed_size`, `stored_size`,
`duration_seconds`, `warnings` (true when borg could not read everything), `exit_code`.

### `get`
`snapshot`, `path`, `kind`, `destination`, `warnings`, `exit_code`.

### `find`
`query`, `hits` (each: `path`, `kind`, `size`, `mtime`, `versions` = distinct (size, mtime) pairs,
`snapshots`, `newest`, `oldest` (snapshot objects), `deleted`, and with `--all-versions`
`occurrences` = `[{snapshot, size, mtime}]`), `truncated`, and `coverage`
(`indexed`, `total`, `unindexed` = names of snapshots the answer does not cover).
Version collapsing is a display heuristic: equal size and mtime can still be different content.

### `history`
`path`, `entries` newest first (`snapshot`, `change` = `added`, `modified` or `removed`, absent when
the version is unchanged from the previous snapshot, `present`, `size`, `mtime`), `unindexed`.

### `index`
`snapshots`, `indexed`, `unindexed`, `vanished`, `rewritten` (names), `clean`.

### `reindex`
Same document as `index` (it is `index --rebuild`).

### `compare`
`a`, `b` (the two snapshot names), `path` (as given, empty for everything), `differences` (`[{path, change, kind}]`,
sorted by path; `change` is `added` (only in B), `removed` (only in A) or `changed`; `kind` is the node kind in the
snapshot that has it, B for `changed`). Files count as changed when size, modification time or type differ; contents
are not read. An empty list means no differences.

### `wake`
`awake` (always `true`; a destination that cannot be woken is an error with exit code 2).

### `drill`
`snapshot`, `checked`, `bytes`, `failures` (`[{path, reason}]`), `ok`. Exit code 3 when `ok` is false.

### `run` (jobs)
`strata run` without paths: `busy` (another run holds the lock), `jobs` (`job`, `result` = `ok`,
`warning`, `failed` or `skipped`, `snapshot`, `stored_size`, `duration_seconds`, `error`, `detail`),
`stages` (nine, in order: `lock`, `probe`, `capacity`, `snapshot`, `retention`, `compact`, `verify`,
`index`, `record`, each with `status` `ok`, `failed`, `skipped` or `deferred`), `warnings`, `fatal`
(why the run stopped early, or empty), `exit_code`.

### `verify`
`tiers`: per tier `tier` (`structure`, `full`, `drill`), `result`, `error`, `duration_seconds`; `exit_code`.
When another strata run holds the lock nothing is verified: `skipped` (a message string, present only
then) is set, `tiers` is empty and the exit code is 0.

### `diagnose`
`findings`: per finding `area`, `status` (`ok`, `warn`, `fail`), `detail`, `hint` (the command that helps); `exit_code`.

### `schedule`
`action` (`install`, `show`, `remove`).
- `install`: `directory` (the systemd user unit directory), `units` (files written), `enabled`,
  `calendar`, `random_delay_seconds`, `min_battery`.
- `show`: `installed` (false alone when nothing is installed); otherwise `directory`, `calendar`,
  `random_delay` (the unit's text, not seconds), `verify_calendar`, `persistent`, `battery_condition`
  (true when the battery start condition is present).
- `remove`: `removed`.

`schedule check` is the timers' start condition and prints no document.

### `mount`
`mountpoint` (absolute path), `snapshot` (the mounted snapshot name; empty with `all`), `all` (true when every
snapshot is mounted, one folder each).

### `unmount`
`mountpoint` (absolute path).

### `status`
`jobs`: per job `job`, `last_attempt`, `last_success`, `duration_seconds`, `bytes`, `snapshot_name`,
`snapshot_id`, `result`, `exit_code`, `error` (bounded excerpt).

### `add`, `rm`
`job`, `changes` (per argument `path`, `action`), `overlay` (the file written).

### `purge`, `forget`
`ok`, `steps` (per step `step`, `name`, `status` of `ok`, `skipped`, `warning` or `failed`, `detail`),
`affected` (snapshot names), `safety_snapshot`, `rolled_back`, `expired`, plus `path` and `dry_run` (purge)
or `snapshot` (forget); `error` when `ok` is false.

### `provision`
`ok`, `steps` (`name`, `status` of `ok`, `skipped` or `failed`, `detail`), `dataset`, `mountpoint`,
`repo_path`, `account`, `timer`, `append_only`; `error` when `ok` is false.

### `home` (no destination configured)
`{"configured": false, "setup_command": "…", "config_path": "…"}`.

## Exit codes

0 success; 1 partial (warnings); 2 destination unreachable; 3 repository error (lock, corruption,
authentication); 4 configuration or usage error; 5 not found (a path or snapshot does not exist; an
extension of the exit codes in [ADR 0007](adr/0007-minimal-cli.md)); 130 interrupted.
