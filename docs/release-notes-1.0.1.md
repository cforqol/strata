<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# strata 1.0.1

Hardening release after the 1.0.0 security and QA review. No new commands and no schema change.

## Fixes
- `get` never replaces a file created while it is extracting (#56).
- `open` refuses an unsafe temporary folder (#57).
- `provision` refuses an existing account that strata did not create (#58).
- Index files are mode 0600, a foreign file is never deleted, and the database address is escaped (#59).
- `purge` warns that storage snapshots keep the purged data; a failed index scrub deletes the index (#60).
- Key export is atomic with mode 0600; Unicode format characters are stripped from names; mounts are re-checked after taking the lock; no rollback after a `forget` lock failure; the passphrase command is cached (#61).
- Tests: webhook, fast mount-warning test, architecture rule for test fixtures (#62).
- Selector: relative numbers are bounded, month ends are clamped, the date's day is kept; timeouts exit 2 (#63).
- Release workflow publishes the release, gated on CI; pinned toolchain and golangci-lint; Dependabot; SECURITY.md (#64).
- Documentation brought in line with the code (#65).

## Known issues and deferred
- Hidden maintenance commands `compare`, `wake` and `reindex` (plan 7.1) are not implemented.
- Test hygiene (#62): shared seeded borg repositories, sleep removal, context threading in the index store and stricter lint are deferred.
- A borg 1.2 / 1.4 test matrix in CI is deferred (#64).
- Unchanged from 1.0.0: Linux only; mount needs FUSE in borg; a SIGKILL during purge cannot roll back automatically; provisioning is tested against doubles, not a live server.

## Upgrade / rollback
No migration from 1.0.0. Existing index files are rebuilt if unreadable; permissions are tightened on next use.
