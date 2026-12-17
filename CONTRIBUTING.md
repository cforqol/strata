<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# Contributing

- No CLA: contributions are accepted under AGPL-3.0-or-later (inbound = outbound).
- Tests first; `make test` and `make lint` must pass. CI fails when total coverage (`make cover`) is below 90%.
- Conventional commits (`feat(core): ...`) with a ticket reference and a `Version: X.Y.Z` trailer. Work on `X.Y.Z` milestone branches.
- Never commit keys, passphrases or credentials.
- Release notes live in `docs/`: tag `X.Y.0` uses `release-notes-X.Y.md`, any other tag `X.Y.Z` uses `release-notes-X.Y.Z.md` (the release workflow reads that file).
- Every `.go`, `.sh`, `.yaml`/`.yml` and `Makefile` starts with `SPDX-License-Identifier: AGPL-3.0-or-later` (`//` in Go, `#` elsewhere). `go test ./internal/licensing` enforces it.
- Layering: `internal/core` must never depend on `internal/policy` (ADR 0002).
- Markdown files start with `<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->`.

## Testing

- `make test` runs `go test -race ./...`; `make lint` runs golangci-lint; `make cover` writes `coverage.out` and prints the total (CI gate: 90%).
- Integration tests use a real `borg` (internal/borgtest) and skip when it is missing. Set `STRATA_REQUIRE_BORG=1` (CI does) to fail instead of skip.
- Performance targets ([ADR 0012](docs/adr/0012-performance-targets.md)) run only with `STRATA_PERF=1` (`make perf`); `STRATA_PERF_SLACK=3` multiplies the time budget on slow shared runners.
- Fuzz targets: `FuzzParseSelector`, `FuzzNormalizePath` (core), `FuzzParse`, `FuzzParseSpan`, `FuzzOverlayDecode` (config), `FuzzParseRetention`, `FuzzCleanPurgePath`, `FuzzParseAuthorizedKey` (policy). Seeds run in the normal tests; to fuzz one, e.g. `go test ./internal/core -run '^$' -fuzz '^FuzzParseSelector$' -fuzztime 30s` (CI runs each for 10 s).
