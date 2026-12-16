<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# strata 0.3.0

Search and history across every snapshot, instantly, plus a restore drill.

## Features
- Disposable SQLite index (pure Go, still one static binary) bound to the repository id; rebuilt on
  mismatch, schema change or corruption (#18, ADR 0013).
- Indexing is atomic per snapshot and memory bounded: interruption leaves nothing, a partial
  snapshot is never reported complete (#19).
- Never a prerequisite: unindexed snapshots are answered from the repository while a detached
  background indexer is scheduled; find, history and drill index what they miss and say so on the
  first, slow run (#20).
- `strata find`: substring or glob over names (or paths with `-p`), ranked exact, prefix,
  substring, shallow first; filters for job, dates, sizes, latest-only and deleted-only; versions
  collapsed for display (heuristic, expandable with `--all-versions`). 30 snapshots search in
  about 50-80 ms (#21).
- `strata history PATH`: every version, including the snapshot where the path vanished (#22).
- `strata drill`: restores a size-stratified sample to a temporary directory, verifies size and
  content, reports; exit 3 on failure (#23).
- Freshness: results state which snapshots are unindexed; vanished snapshots are removed and
  rewritten ones invalidated; `strata index --status` and `--rebuild` (#24).

## Fixes
- The implicit root directory of a snapshot has an empty name (was ".").

## Known issues and deferred
- First index costs about 100 microseconds per entry (minutes for millions of files); it runs once.
- #49: foreground indexing while a background indexer writes can wait up to 10 s then fail;
  read-consistency of search under a concurrent reconcile.
- `--job` filters on snapshot name prefixes until jobs exist (0.4.0).

## Upgrade / rollback
No migration. The index lives in the state directory and may be deleted at any time.
