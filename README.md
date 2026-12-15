# strata

A file manager for Borg backups: browse, search, and retrieve any version of any
file, from any point in time.

Status: pre-release (0.1.0 in progress). One small Go executable; the only
runtime dependencies are `borg` and a standard SQLite client.

## Development

    make test   # go test -race ./...
    make lint   # golangci-lint
    make build  # bin/strata

See `CONTRIBUTING.md` and `docs/adr/`. License: AGPL-3.0-or-later.
