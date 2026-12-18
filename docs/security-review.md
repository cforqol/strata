<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# Security review

Scope: strata 1.0.4 (client only; the backup server is stock borg behind a restricted ssh key). First reviewed at 1.0.0, updated for the 1.0.1 to 1.0.4 fixes.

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
| Supply chain | Few dependencies, lockfile, CI runs `govulncheck` (pinned version, Go 1.27.5), gitleaks, pinned actions, pinned golangci-lint, Dependabot; tests, fuzzing and perf use Go 1.24 (floating patch release) while the vulnerability scan and release builds pin Go 1.27.5 | CI workflow |
| Foreign SQLite files (1.0.2) | The index never modifies a SQLite file that is not a strata index; one holding foreign tables is left untouched | index tests |
| Stale locks (1.0.2) | Cleared only when the lock owner's host matches this host exactly; the roster is re-read before clearing; PIDs are bounded | adapter lock tests |
| Configuration trust (1.0.2) | The configuration file (it can run hooks and commands) must not be group or world writable nor owned by another user; overlay entries for jobs the file no longer defines are ignored with a warning | config tests |
| Overlay trust (1.0.4) | The overlay file must not be group or world writable nor owned by another user (refused); a group or world writable configuration folder only produces a warning, since user-private-group homes are common | config tests |
| Atomic writes (1.0.4) | State, overlay and scheduling units are written through one shared helper (`internal/atomicfile`): temporary file, then rename | atomicfile and policy tests |
| Staged authorized_keys (1.0.4) | `provision` installs the restricted key to `authorized_keys.strata-new` with `install` from standard input, then `mv -T`; links are refused first | provision tests (against doubles) |
| Borg compatibility CI (1.0.4) | The `borg-compat` job runs the real-borg tests on pinned, checksummed borg 1.2.8 and 1.4.1 | CI |
| Borg safety switches (1.0.2) | `BORG_RELOCATED_REPO_ACCESS_IS_OK` and `BORG_UNKNOWN_UNENCRYPTED_REPO_ACCESS_IS_OK` are forced to `no` and only the configuration `env` can change them | adapter tests |
| Terminal output (1.0.2) | Errors printed to the terminal are sanitized (control and Unicode format characters become `?`) | frontend tests |
| Release integrity | Static, trimpath builds with `SHA256SUMS`; tag must equal `internal/version/VERSION`; publishing is gated on CI (ADR 0021) | release workflow |

## Residual risks (accepted, documented)

- A SIGKILL or power cut during a purge cannot roll back automatically (see the disaster-recovery runbook).
- A purgeable repository trusts the client: a compromised client can delete history. Append-only is the default for remote repositories.
- `govulncheck` against an old local Go toolchain reports standard-library findings; releases are built with the current stable Go, and CI scans with it.
- Provisioning is tested against doubles, not a live server.

## Dependency audit

`govulncheck ./...` runs in CI on every push. Findings in modules that are required but not called do not fail the build; findings reachable from strata code do.
