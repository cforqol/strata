<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# strata user guide

strata is a file manager for Borg backups. It never changes how your data is stored; it makes the
snapshots easy to browse, search and retrieve.

## Install

Download `strata-VERSION-linux-amd64` (or `-arm64`) and `SHA256SUMS` from the release page, check
with `sha256sum -c --ignore-missing SHA256SUMS`, make the file executable and put it on your PATH.
Install `borgbackup` 1.2 or newer 1.x. From source: `make build`.

## First setup

    strata init --repo-path /srv/borg/laptop --passphrase-file ~/.config/strata/pass --create-repo
    strata schedule install

`init` is non-interactive: it asks nothing. It writes one configuration file, once, and prints the
three things you must keep safe (see the disaster-recovery runbook). Choose the history protection
with `--history append-only` (safe against a compromised client; `strata purge` is unavailable) or
`--history purgeable` (allows `strata purge`; history is only as safe as this client). Without the
flag the default is append-only for a remote repository (`--host`) and purgeable for a local one.
After writing, `init` prints the trade-off of the mode in effect; to change it later edit
`append_only` in the configuration file (and the server key restriction).

## Everyday use

| Goal | Command |
| --- | --- |
| See snapshots | `strata` or `strata list` |
| Browse | `strata ls -l docs`, `strata shell` |
| Find a file anywhere in history | `strata find invoice`, `strata history docs/a.txt` |
| Get a file back | `strata get -s @~3d docs/a.txt .` |
| Bulk work with normal tools | `strata mount DIR`, then `strata unmount DIR` |
| See what changed between two snapshots | `strata compare @~7d @latest docs` |
| Wake the backup server | `strata wake` (needs the configuration file) |
| Rebuild the search index | `strata reindex` (same as `strata index --rebuild`) |
| Back up now | `strata run` |
| Protect or stop protecting a path | `strata add PATH`, `strata rm PATH` |
| Check health | `strata diagnose`, `strata status`, `strata verify --due` |

Snapshot selectors: `@latest`, `@2024-11-20`, `@2024-11-20T15:04`, `@~3d`, or a snapshot name.
Machine-readable output: add `--json` ([format](json-output.md)).

## Removing data from history

- `strata forget SNAPSHOT` deletes one snapshot after you restate its name.
- `strata purge PATH` removes a path from every snapshot (a leaked secret, say). It takes a storage
  snapshot first, rewrites, compacts, proves the path is gone and rolls back on failure. Use
  `--dry-run` to preview. Both refuse while anything is mounted or a run is active. On a server with storage snapshots, the purged data stays inside them (the safety snapshot and every `strata-auto` snapshot) until they expire; destroy those on the server to remove it sooner.

## Files strata keeps

| File | Contents | If lost |
| --- | --- | --- |
| configuration (TOML) | what to protect, destination | rerun `strata init` |
| `overlay.toml` | paths added or removed with `add`/`rm` (a `.bak` of the previous version is kept) | re-add paths |
| `state.json` | last attempt and success per job | history of runs only |
| search index (SQLite) | disposable search cache | rebuilds itself |

Details in [ADR 0017](adr/0017-plain-text-persistence.md).

## More

- [Disaster recovery](runbooks/disaster-recovery.md)
- [Capacity, retention and wake](runbooks/capacity-and-operations.md)
- [Security review](security-review.md)
