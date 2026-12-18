<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# strata 1.0.4

Hardening and maintenance release (#83-#92). New commands: `compare`, `wake`, `reindex`. No schema change.

## New
- `strata compare [-L N] SEL_A SEL_B [PATH]` lists what differs between two snapshots (#92). `strata wake` wakes the destination and waits until it answers (needs the configuration file). `strata reindex` is `index --rebuild`. See [json-output.md](json-output.md).

## Fixes and hardening
- `init` writes the configuration file last, so a failed repository creation can be retried (#83).
- One shared helper, `internal/atomicfile`, writes the state, the overlay and the scheduling units (#84).
- `provision` stages `authorized_keys` with `install` from standard input to `authorized_keys.strata-new`, then `mv -T` (#85).
- `get` warns when the no-replace rename (`renameat2` NOREPLACE) is unavailable (#86).
- The lock-mismatch error names this host and mentions `BORG_HOST_ID` (#87).
- Configuration trust (#88): an overlay file that is group or world writable, or owned by another user, is refused. A group or world writable configuration folder only gives a warning, since user-private-group homes are common.
- A selector name of the maximum length (4096 bytes) parses again from its canonical `@=NAME` form (found by the fuzz job).
- A lock owner that exited but was not yet reaped (a zombie) now counts as gone, so a crashed holder's stale lock is cleared; found by the new borg-compat job with the standalone borg binaries.

## Tests and CI
- Index package coverage 86.4% to 88.1% (#89, partly; the rest are error branches).
- New CI job `borg-compat` runs the adapter, policy, index and frontend tests on pinned, checksummed borg 1.2.8 and 1.4.1 (#91).

## Decided (#90)
- The 1.1 s sleeps in tests stay: `strata run` uses borg's real clock and snapshot order needs distinct seconds (3 s in total).
- The context in `index.Open` and the calls it makes internally stays `Background`: `Open` has no caller context and the calls are bounded by `busy_timeout`.
- Fixtures are already shared through `borgtest.Shared`.

## Known issues and deferred
- Index coverage to 90%.
- Linux only; a SIGKILL during purge cannot roll back automatically.
- Provisioning is tested against doubles, not a real server.

## Upgrade and rollback
No migration from 1.0.3. A group or world writable overlay file is now refused: run `chmod go-w` on it.
