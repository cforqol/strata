# strata

A file manager for Borg backups: browse, search, and retrieve any version of any
file, from any point in time.

Status: pre-release (0.1.0). One small Go executable; the only runtime dependency
is `borg` (1.2 or newer 1.x).

## Try it (0.1.0)

    export STRATA_REPO=/path/to/borg/repo        # or --repo
    export STRATA_PASSPHRASE_FILE=~/.strata-pass  # optional, mode 0600, or --passphrase-file
    strata run ~/Documents          # create a snapshot now
    strata list                     # snapshots, newest first
    strata cat -s SNAPSHOT docs/a.txt > a.txt

| Command | What it does |
| --- | --- |
| `strata list` | List snapshots (also what plain `strata` shows when a repo is set) |
| `strata cat [-s SNAPSHOT] PATH` | Stream a file to standard output (default: newest snapshot) |
| `strata run [--name N] PATH...` | Minimal backup now (`--one-file-system` by default) |

Exit codes: 0 ok, 1 partial, 2 destination unreachable, 3 repository error, 4 configuration,
5 not found (extension, see ADR 0007), 130 interrupted.

Passphrases come from a restricted-permission file and reach borg over an inherited pipe, never
from a plain environment variable or argv. Borg is always run with an explicit argv, never a shell.

## Development

    make test   # go test -race ./...
    make lint   # golangci-lint
    make build  # bin/strata

Layout: `internal/adapter` (borg), `internal/core` (virtual filesystem), `internal/policy`
(jobs, later), `internal/frontend` (CLI). See `docs/` (ADRs, features, service logic, roadmap)
and `CONTRIBUTING.md`. License: AGPL-3.0-or-later.
