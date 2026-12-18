<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# strata 1.0.5

Small polish release for the findings left over from 1.0.4 (#94-#97). No new commands, no schema change.

## Fixes
- `compare` suggests a smaller PATH or `-L` when the tree is too large (#94).
- Configuration warnings (a writable configuration folder, overlay entries for removed jobs) are printed once for every command that reads the configuration, not only `run`. They are not printed with `--json` or in the shell (#95).
- `init` says to run again without `--create-repo` when the repository was created but the key export or the configuration write failed (#96).

## Known issues and deferred
- Coverage (#97): the index package stays at 88.1% and `internal/atomicfile` at 68%; what is left are error branches (`Chmod`, directory sync) that need fault injection on the operating system.
- Linux only; a SIGKILL during purge cannot roll back automatically; provisioning is tested against doubles, not a live server.

## Upgrade and rollback
No migration from 1.0.4.
