<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# strata 0.1.0

First release: create and browse Borg snapshots.

## Features
- Borg adapter: argv-only execution (no shell), JSON parsing with one validation chokepoint,
  typed errors (auth, lock, corruption, unreachable, capacity, ...), bounded retries, timeouts,
  passphrase via restricted file or command passed over an inherited pipe (#3).
- Stale repository lock handling: cleared only when the owner is local and dead (#4).
- Core virtual filesystem: snapshots, resolve, children (with implicit directories) (#5) and
  streaming file content that never buffers whole files (#6).
- CLI: `strata list`, `strata cat [-s SNAPSHOT] PATH`, `strata run PATH...`, `--version` (#7).
- Architecture test enforcing layer dependency direction (#2); fixture borg repo helper (#8).

## Security
- No shell anywhere; hostile file names verified end to end. Plain passphrase environment
  variables are stripped from borg's environment. Error text is bounded and redacted.

## Known issues and deferred
- Hardlinked files cannot be opened yet (#46, 0.2.0). Selectors, teaching errors, config file,
  `init`, machine-readable output arrive in 0.2.0.

## Upgrade / rollback
Nothing to migrate. Requires borgbackup 1.2 or newer 1.x.
