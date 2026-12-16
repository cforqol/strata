<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# 6. Core model and the direct implementation

Status: accepted

- Core types: Repository, Snapshot, Node, Version, Change (plan 4.1); contract `core.FS`
  (Snapshots, Resolve, Children, later Open) with a direct implementation that queries the
  repository every time (plan 4.3).
- Paths are slash-separated with no leading slash; parent-directory components are rejected
  (never resolved) so a path cannot escape the snapshot namespace; NUL is rejected.
- Archives made by other tools may lack directory records. The direct core synthesizes
  "implicit" directories from descendants so browsing works on any repository (plan 3.2).
- `Resolve` stops at the first exact match; `Children` keeps only direct children, so memory
  is bounded by directory width, not subtree size.
- Snapshots are newest first, ties broken by name for determinism.
- Errors: `ErrPathNotFound`, `ErrNotDir`, `ErrNotFile`, `ErrInvalidPath` wrapped in a `PathError`
  carrying snapshot and path (feeds teaching errors, plan 7.5). Adapter failures pass through.

## Open stream (ticket #6)
`core.Open` resolves the node first and requires a regular file, because `borg extract --stdout`
treats the path as a subtree prefix: a missing path silently yields no output and a directory
yields concatenated contents. The adapter streams borg's stdout through a pipe (never buffered);
reading to EOF reports borg's typed failure instead of `io.EOF` when borg exited with an error, so
a truncated stream is never mistaken for a complete one. Closing early sends SIGTERM so borg
releases its lock. Known limitation: hardlink entries (borg type `h`) map to `KindOther` and are
not openable in 0.1.0 (tracked as a gap ticket).
