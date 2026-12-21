<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# 21. Release and CI

Status: accepted

Shipped across 1.0.0 (#42, #45) and 1.0.1 (#64).

- **Pinned inputs.** Every GitHub action is pinned to a commit SHA (version in a comment). The Go
  toolchain is fixed: 1.26 for tests, fuzz and performance jobs; one fixed current release for the
  vulnerability scan and the release builds. golangci-lint is pinned (v2.16.0); gitleaks is pinned and
  its download is checked against a SHA-256 sum. Dependabot proposes weekly updates for actions and Go
  modules.
- **Checks.** gofmt, `go vet`, tests with the race detector and a 90% coverage gate against real borg
  (`STRATA_REQUIRE_BORG=1`), golangci-lint, a secret scan, the plan-15 performance targets with slack,
  `govulncheck` (pinned v1.11.0; v1.1.4 panics on the current Go, see FAIL-004) and a 10-second fuzz
  smoke run of every fuzz target. Every job has a timeout.
- **Release workflow.** A tag `X.Y.Z` triggers: verify that the tag equals `internal/version/VERSION` and
  that the release notes file exists; run the whole CI workflow (`workflow_call`); only then build static
  `CGO_ENABLED=0` linux/amd64 and linux/arm64 binaries with `-trimpath` and a `SHA256SUMS` file
  (`scripts/build-release.sh`); finally a `publish` job, the only one with write permission, creates the
  GitHub release with the notes, or uploads to an existing one.
- **Policy.** A tag that fails CI is never built or published. SECURITY.md describes how to report
  vulnerabilities.
- **Deferred.** A borg 1.2 / 1.4 test matrix.
