<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# strata 1.0.2

Hardening release after the 1.0.1 review. No new commands and no schema change.

## Fixes
- The index never modifies a SQLite file that is not a strata index (#73).
- Errors printed to the terminal are sanitized (#74).
- Stale-lock clearing requires an exact host match, re-reads the lock roster before clearing and bounds process ids (#75).
- Test isolation: unique snapshot names, and the runner uses an injected mount table instead of the host's (#76).
- The adapter builds on non-unix platforms, and the race job has a timeout (#77).
- The overlay is validated before it is written, so `add` and `rm` refuse a bad entry (#78).
- Configuration file trust check: a file that is group or world writable, or owned by another user, is refused; overlay entries for jobs the configuration no longer defines are ignored with a warning (#78).
- Borg's relocation and unencrypted-repository switches are forced off unless the configuration `env` sets them; passphrase reading is bounded; state healing applies only to malformed JSON; read-only copies made by `open` can be removed (#78).
- Failure-injection tests for state, units, overlay writes, pipes and live locks (#77).
- Documentation brought in line with the code: runbooks, user guide, json-output, security review, roadmap, contributing (#79).

## Known issues and deferred
- #74, #77 and #78 are complete only in part; the items below are tracked in the 1.0.3 milestone.
- Shared seeded borg repositories for tests, removal of test sleeps, and context threading in the index store.
- A borg 1.2 and 1.4 test matrix in CI.
- Hidden maintenance commands `compare`, `wake` and `reindex` are not implemented.
- A shared atomic-write helper.
- `provision` writes the key with `mv` and the account shell is `nologin`.
- `init` writes the configuration file last.
- `notify-send` text is not escaped for Pango markup.
- Unchanged: Linux only; mount needs FUSE in borg; a SIGKILL during purge cannot roll back automatically; provisioning is tested against doubles, not a live server.

## Upgrade and rollback
No migration from 1.0.1. A configuration file that others can write is now refused: run `chmod go-w` on it.
