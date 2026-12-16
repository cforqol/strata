<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# strata

A file manager for Borg backups: browse, search, and retrieve any version of any
file, from any point in time.

Status: 1.0.1. See [docs/user-guide.md](docs/user-guide.md). One small Go executable; the only runtime dependency
is `borg` (1.2 or newer 1.x).

## Try it

    strata init --repo-path /srv/borg/laptop --passphrase-file ~/.config/strata/pass --create-repo
    strata run ~/Documents          # create a snapshot now
    strata                          # snapshots, newest first
    strata ls -l docs               # browse the latest snapshot (add -s @2024-11-20 or -s @~3d)
    strata get -s @~3d docs/a.txt . # copy it out; a missing path teaches where it does exist

| Command | What it does |
| --- | --- |
| `strata list` | Snapshots, newest first (plain `strata` shows this once configured) |
| `strata schedule install` | Install systemd timers for runs and verification (persistent, idle priority, randomized delay, battery aware) |
| `strata schedule show` / `strata schedule remove` | Show the installed timers, or remove them |
| `strata schedule check [--min-battery PCT]` | The timers' start condition: exits 1 (skip this run) on low battery; not for interactive use |
| `strata add PATH` / `strata rm PATH` | Protect or stop protecting a path from the next snapshot on; written to a plain-text overlay, your config file is never modified |
| `strata provision --admin U@H ...` | Set up a ZFS backup server over ssh: per-client dataset, restricted key, snapshot timer, verification pass |
| `strata mount [-s SEL \| --all] DIR` | Expose a snapshot (or every snapshot) as a read-only filesystem in an existing empty folder (Linux; needs FUSE in borg) |
| `strata unmount DIR` (alias `umount`) | Unmount it; unmount before `purge` or `forget`, which refuse while anything is mounted |
| `strata forget SNAPSHOT` | Delete exactly one snapshot (restate its name; behind a storage snapshot; not for append-only repositories; needs the config file) |
| `strata purge PATH` | Remove a path from every snapshot, behind a storage snapshot with rollback; `--dry-run` shows what would change; needs the config file. Storage snapshots keep the purged data until they expire |
| `strata verify --due` | Weekly structure check, monthly full verification, weekly restore drill |
| `strata diagnose` | Read-only health check, with the command that fixes each finding |
| `strata shell` (alias `sh`) | Interactive session: prompt with snapshot and folder, `cd`, `ls`, `snap`, `older`/`newer`, `cat`, `get`, `find`, Tab completion |
| `strata run [--job A,B]` | Run the configured jobs: snapshot, retention, compact, verify, index, record |
| `strata status` | Last attempt and last success of every job |
| `strata ls [-s SEL] [-l] [-H] [-t [-L N]] [PATH]` | List a folder: short, long, tree |
| `strata find [-p] [--job J] [--after D] [--before D] [--min-size S] [--max-size S] [--latest\|--deleted] [--all-versions] [-n N] [--no-index] QUERY` | Search names across every snapshot (substring or glob) |
| `strata history PATH` | Every version of a path, including the snapshot where it vanished |
| `strata drill [-s SEL] [-n N] [--seed N]` | Restore a size-stratified sample to a temporary place and verify it |
| `strata index [--status\|--rebuild]` | Inspect or rebuild the search index (it builds itself when needed) |
| `strata cat [-s SEL] PATH` | Stream a file to standard output |
| `strata get [-s SEL] PATH DEST` | Copy a file or folder out (never overwrites) |
| `strata open [-s SEL] PATH` | Extract to a temporary place and open with the desktop handler |
| `strata run [--name N] PATH...` | Minimal backup now (`--one-file-system` by default) |
| `strata init --repo-path P ...` | One-time setup: writes the config once, prints what to keep safe |

`SEL` is `@latest` (default), `@2024-11-20`, `@2024-11-20T15:04`, `@~3d` or a snapshot name.
`--json` prints a versioned machine-readable document ([docs/json-output.md](docs/json-output.md)).
Configuration is one TOML file written once by `init` ([ADR 0009](docs/adr/0009-config-format.md));
`--repo PATH` browses any Borg repository with no configuration at all.

Global flags go before the command: `--repo PATH`, `--config FILE`, `--passphrase-file FILE`, `--json`,
`--verbose` (debug log on standard error), `--version` and `--help`. Environment: `STRATA_REPO`,
`STRATA_PASSPHRASE_FILE` and `STRATA_CONFIG` stand in for the matching flags (paths only, never a secret);
`STRATA_NO_INDEX` (any value) ignores the search index. `purge` and `forget` need the configuration file
(it records the append-only setting and the storage dataset), so `--repo` alone is not enough for them.

Exit codes: 0 ok, 1 partial, 2 destination unreachable, 3 repository error, 4 configuration,
5 not found, 130 interrupted.

Passphrases come from a restricted-permission file or a command and reach borg over an inherited
pipe, never from a plain environment variable or argv. Borg is always run with an explicit argv,
never a shell.

## Development

    make test   # go test -race ./...
    make lint   # golangci-lint
    make build  # bin/strata

Layout: `internal/adapter` (borg), `internal/core` (virtual filesystem), `internal/index` (disposable
SQLite search index), `internal/config`, `internal/policy` (jobs, scheduling, verification, notifications,
forget, purge, provisioning), `internal/frontend` (CLI), `internal/borgtest` (real-borg test fixtures),
`internal/version`, `internal/arch` and `internal/licensing` (architecture and header tests). See `docs/` (ADRs, features, service logic, roadmap)
and `CONTRIBUTING.md`. License: AGPL-3.0-or-later.

## Retention in one line

`retention = "daily=7 weekly=4 monthly=6"` keeps the newest snapshot of each of the last 7 days,
4 weeks and 6 months. The number of snapshots is nearly free, because identical data is stored
once; what costs space is churn, the volume of data that changes between snapshots. Most people
over-think retention and under-think churn.
