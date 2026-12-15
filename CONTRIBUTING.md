# Contributing

- No CLA: contributions are accepted under AGPL-3.0-or-later (inbound = outbound).
- Tests first; `make test` and `make lint` must pass. Coverage on changed code is at least 90%.
- Conventional commits (`feat(core): ...`) with a ticket reference and a `Version: X.Y.Z` trailer. Work on `X.Y.Z` milestone branches.
- Never commit keys, passphrases or credentials.
- Every `.go`, `.sh`, `.yaml`/`.yml`, `Dockerfile` and `Makefile` starts with `SPDX-License-Identifier: AGPL-3.0-or-later` (`//` in Go, `#` elsewhere). `go test ./internal/licensing` enforces it.
- Layering: `internal/core` must never depend on `internal/policy` (ADR 0002).
