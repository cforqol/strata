<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# strata 1.0.3

Small hardening release (#80). No new commands, no schema change.

## Fixes
- Desktop notifications escape `&`, `<` and `>`, so file names are never rendered as markup.
- `init` prints the exported key path sanitized.
- The passphrase command's error output is bounded like its standard output.
- A deadline or cancel that fires before borg starts is reported as a timeout or a cancellation instead of an unknown error (this made a test flaky).

## Decided against
- Account shell `nologin` for `provision`: sshd runs a forced command through the account's login shell, so `nologin` would stop `borg serve` from starting. The account keeps `/bin/sh`; the key restriction (`command=`, `restrict`) is what confines it.

## Known issues and deferred
- `init` still writes the configuration before creating the repository.
- A shared atomic-write helper; `provision` key write via a temporary file and `mv`.
- A warning when the no-replace rename is unavailable; a hint when this host's own lock is recorded under another name.
- The configuration trust check covers the file, not its directory or the overlay.
- Index package coverage is 86%.
- Shared seeded borg repositories for tests, test sleeps, context threading in the index store, a borg 1.2 and 1.4 CI matrix; `compare`, `wake` and `reindex` are not implemented.
- Linux only; a SIGKILL during purge cannot roll back automatically.

## Upgrade and rollback
No migration from 1.0.2.
