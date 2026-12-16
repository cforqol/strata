<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# Pre-1.0 security review

Scope: strata 1.0.1 (reviewed at 1.0.0, updated for the 1.0.1 fixes) (client only; the backup server is stock borg behind a restricted ssh key).

## Assets and trust boundaries

| Asset | Boundary |
| --- | --- |
| Repository passphrase | user file or command -> strata -> borg over an inherited pipe |
| Backed-up data | client -> ssh -> server (client-side encryption; the server never sees plaintext) |
| Search index | local file; contains path names, sizes and times, never file contents |
| Provisioning credentials | admin ssh session, used only by `provision`, `forget`, `purge` |

## Findings and controls

| Area | Control | Evidence |
| --- | --- | --- |
| Passphrase handling | Read from a mode-restricted file or an argv command; handed to borg on an inherited descriptor (`BORG_PASSPHRASE_FD`); never an environment variable or argv; redacted from borg output and errors | adapter tests for pipe, redaction and permissions |
| Restricted key | Provisioned key is limited to `borg serve --restrict-to-path` (append-only by default for remote repositories); the key line is validated to one plain line | `FuzzParseAuthorizedKey`, provisioning tests |
| Index contents | Names, sizes, times only; derived and disposable; files are mode 0600, a foreign file is never deleted, a failed purge scrub deletes the index; purged names are scrubbed | index tests, ADR 0017 |
| Argument safety | Borg and ssh are run with explicit argv, `--` before positionals, never through a shell; words sent to a remote shell are validated | adapter argv tests, `FuzzCleanPurgePath` |
| Destructive operations | `forget` and `purge` restate the target, hold the run lock, refuse while mounted, take a safety snapshot and roll back on failure | ADR 0018 |
| Path handling | Snapshot paths normalised; `..` and NUL rejected; extraction never overwrites, even a file created during extraction | `FuzzNormalizePath`, get tests |
| Configuration input | Strict TOML decoding, unknown keys rejected, validation errors typed | `FuzzParse`, `FuzzOverlayDecode`, `FuzzParseSpan` |
| Mount | Read-only by borg's mount default (strata passes no write option), mount point must be an empty folder, option-looking values rejected | mount tests |
| Supply chain | Few dependencies, lockfile, CI runs `govulncheck` (pinned, current Go), gitleaks, pinned actions, pinned Go toolchain and golangci-lint, Dependabot | CI workflow |
| Release integrity | Static, trimpath builds with `SHA256SUMS`; tag must equal `VERSION`; publishing is gated on CI (ADR 0021) | release workflow |

## Residual risks (accepted, documented)

- A SIGKILL or power cut during a purge cannot roll back automatically (see the disaster-recovery runbook).
- A purgeable repository trusts the client: a compromised client can delete history. Append-only is the default for remote repositories.
- `govulncheck` against an old local Go toolchain reports standard-library findings; releases are built with the current stable Go, and CI scans with it.
- Provisioning is tested against doubles, not a live server.

## Dependency audit

`govulncheck ./...` runs in CI on every push. Findings in modules that are required but not called do not fail the build; findings reachable from strata code do.
