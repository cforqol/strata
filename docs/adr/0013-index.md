<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# 13. The disposable SQLite index

Status: accepted

Plan 5 asks for a disposable index that accelerates the core and never replaces it. Decisions:

- **Driver: `modernc.org/sqlite`, pinned to v1.38.2.** Pure Go, so `CGO_ENABLED=0` still gives one
  static binary (ADR 0003). The alternative (`mattn/go-sqlite3`) needs cgo and a C toolchain per
  target. v1.38.2 is the newest release that builds with Go 1.24 (later ones require 1.26); raise
  both together when the toolchain moves. Cost: the driver is several times slower than C SQLite
  and charges per bound parameter, which shaped the write path (below).
- **Model (plan 5.2).** `snapshots` (name, archive id, time, status, indexed_at), `paths` (unique
  path, parent path, basename, kind, depth) and `versions` (path x snapshot, with size, mtime, mode,
  owner, link data and an implicit flag). The versions row also carries the metadata `core.Node`
  needs, so the indexed core can answer `Resolve`, `Children` and `Subtree` exactly like the direct
  one; a differential test asserts equal answers. Directories the archive only implies are written
  as implicit versions at index time.
- **Fingerprint (plan 5.3).** The repository id (borg's) is stored in `meta`; a different id on
  first use rebuilds the index. A schema version does the same; an unreadable file is deleted and
  recreated. Nothing in the index is precious.
- **Atomic, bounded indexing.** One snapshot is one transaction in which the snapshot row becomes
  `complete` last, so interruption, cancellation or an error rolls everything back and a partial
  snapshot is never reported complete (leftover non-complete rows are also dropped on open).
  Entries stream from the adapter and are written in batches of 2000; memory holds the batch plus
  the set of directory paths, never the files. Batches travel as one JSON parameter unpacked by
  SQLite (`json_each`): measured, thousands of bound parameters per statement made the driver spend
  80% of the time in binding. Measured speed: about 100 microseconds per entry (30 snapshots of
  10,100 entries in 29 s), so a first index of a very large repository takes minutes; this is why
  search tells the user it is slow once.
- **Drift (plan 5.3-5.4).** `Sync` runs whenever the snapshot list is read: snapshots no longer in
  the repository are removed (and paths nobody references), snapshots with the same name but a
  different archive id (a purge rewrote them) are invalidated and read as unindexed.
  `strata index --status` reports the same drift without changing anything.
- **Lazy indexing (plan 5.5).** `index.FS` serves from the index when a snapshot is complete and
  falls through to the direct core otherwise, recording the snapshot as pending. After the command,
  the CLI starts a detached `strata index --background` (own session; background runs are one at a time through an
  advisory lock, foreground `find`/`history`/`drill` may overlap them harmlessly because writes
  are serialized by SQLite and an already-complete snapshot is skipped; disabled by `index.auto_update = false` or `STRATA_NO_INDEX=1`). `find`, `history`
  and `drill` instead index what they miss in the foreground and say so, because their answer is
  wrong without it; `--no-index` searches only what is indexed and reports the gap.
- **Search (plan 7.3).** Case-insensitive substring on the basename (or full path with `-p`), glob
  when the query has `* ? [`, ranked exact then prefix then substring, then shallower first.
  Version collapsing groups by (size, mtime) for display only and is expandable. "Deleted" means
  present in some indexed snapshot and absent from the newest indexed one. `--job J` filters on
  snapshot names `J` or `J-*`, the naming `strata run --name` encourages, because jobs do not exist
  as a concept until 0.4.0; revisit then. Ranking does not need versions, so candidates are cut to
  the limit before versions are read (80 ms for 30 snapshots instead of 500 ms).
- **History (plan: ticket 22).** Derived from versions per snapshot in time order: added, modified,
  unchanged, and the first snapshot where the path is gone (removed). Re-adding shows added again.
- **Drill (plan 16).** `strata drill` samples up to N regular files per size class (empty, <4 KiB,
  <1 MiB, <64 MiB, larger), pseudo-randomly but reproducibly (seed defaults to the day), restores
  each into a private temporary directory, and requires the restored size to equal the recorded
  size and its SHA-256 to equal that of the stream read from the same snapshot, then deletes the
  directory. The checksum compares two reads of the same stored data (borg verifies its own
  chunk checksums on both), not a digest recorded at backup time, which borg does not keep. Hardlinks stored with their first link are skipped (size recorded as 0). Exit 3 on any
  failure. A drill proves the data can be read back; it cannot prove that the chosen paths were the
  right ones, which is what includes and excludes review is for.
- **Two connections.** Readers use deferred transactions and never take the write lock; every writer
  (indexing, sync, reset) goes through a second handle whose transactions begin as `BEGIN
  IMMEDIATE`. A long background indexing run therefore never blocks `ls`, `cat` or `find`, and
  schema reset is one transaction. `Open` only recreates the file when it holds no index of ours
  (missing tables, not a database, other schema); a busy error is returned, never treated as
  "rebuild".
- **Layering.** `index` imports `core` and `adapter`; `core` and `adapter` never import it; `index`
  must not import policy, frontend or config (arch test updated). The frontend passes the index
  path in, so the index knows nothing about configuration.
