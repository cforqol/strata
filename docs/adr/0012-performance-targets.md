<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# 12. Performance targets for the direct core

Status: accepted

Plan 15 sets targets for phases 1-2. This ADR records how they are measured for the direct
(unindexed) core and what was learned.

- **Measured.** `go test` with `STRATA_PERF=1` (`make perf`, a dedicated CI job with
  `STRATA_PERF_SLACK=3` for shared runners) builds a 50,000-file archive (50 directories of 1000
  files) plus a 256 MiB random file, and asserts:
  1. listing one directory of that archive completes in under 3 s (measured here: about 2 s);
  2. streaming runs at "line rate", interpreted as no slower than raw `borg extract --stdout`
     (ratio at least 0.8, measured on the bytes after the first MiB; here far above 1).
  `make bench` runs the same fixtures as Go benchmarks.
- **Finding 1: borg itself bounds listings.** Borg 1.2 iterates every archive item in Python:
  about 2 s for a path-scoped walk and 6 s for a whole 50k-file archive, regardless of depth. A
  listing scoped to a directory meets the target; **listing the tree root of a large archive does
  not and cannot until the index exists** (0.3.0). `ls` prints nothing special about this yet; the
  index tickets (18-20) are the fix and have this as acceptance data.
- **Finding 2: `Open` costs a resolve.** Opening a file first resolves it (scan of the archive
  items plus borg start-up: about 4 s on a 50k-file archive). The index answers the resolve; kept
  as is because skipping it would make missing files and directories silently yield no data.
- The 1 GB case of the plan is run at 256 MiB to keep the CI job short; the throughput ratio is
  size independent. Set the constants in `internal/core/perf_test.go` to run 1 GiB locally.
