<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# 14. The policy layer: jobs, run sequence, availability, state

Status: accepted

Plan 8 puts everything about *what to protect and when* into `internal/policy`, which core and
adapter never import. Decisions:

- **Jobs (plan 8.1).** `policy.Job` mirrors the configuration job. Defaults: single-filesystem
  traversal (`--one-file-system`, opt out with `CrossFileSystems`), the standard cache excludes
  (config already merges them; `WithDefaults` guarantees them once for jobs built in code), the
  exclusion marker `.nobackup` (`--exclude-if-present`), retention `daily=7 weekly=4 monthly=6`,
  compression `zstd,3`. Snapshots are named `<job>-<UTC timestamp>`. Retention and partial-snapshot cleanup match the
  prefix followed by exactly a timestamp (`<job>-` + `YYYYMMDDTHHMMSSZ`), so a job `home` can never
  touch the snapshots of a job `home-2`; `strata find --job` filters on the plain prefix. Hooks are argument lists run
  without a shell: a failing pre-hook fails (skips) the job, the post-hook always runs and only
  warns.
- **Run sequence (plan 8.2).** `Runner.Run` performs nine stages with the specified failure
  behavior; every collaborator is injected, so the whole sequence is tested with fakes. Exit code is
  the most severe thing that happened: 0 ok, 1 partial (a job failed, was skipped or read with
  warnings), 2 destination unreachable, 3 repository error (authentication, lock, corruption,
  capacity, failed verification), 4 configuration. A held local lock exits 0 with a message (the
  other run is doing the work). The local lock is an `flock`, released by the kernel if the process
  dies. Retention runs only for jobs that made a snapshot, scoped by prefix, followed by one compact.
  The index stage is non-fatal and reported as *deferred* on failure.
- **Capacity (stage 3).** Warns at 85%, aborts at 95%, reported in terms of the destination
  (dataset, host or volume). Only local repositories can be measured (statfs); for remote
  destinations the stage reports "skipped" rather than guessing. Measuring a remote or ZFS dataset
  belongs with provisioning (0.7.0).
- **Availability and wake (plan 8.3).** `Availability.Ensure`: one short probe (TCP to the SSH port,
  or existence of a local repository path), then the wake request, then polling at a fixed interval
  until `wake_timeout`, printing the elapsed wait; on timeout a distinct unreachable error that
  names the next step. Packet: standard 102-byte magic packet over UDP to port 9, sent to the
  configured broadcast address (the subnet-directed broadcast is preferred: with no `broadcast` configured it is derived from the
  interface that routes to the destination, and the global broadcast is the fallback). With `wake_relay` set the packet is sent from that host
  over `ssh ... wakeonlan -i BROADCAST MAC` (needs the `wakeonlan` tool there); without it, a client
  outside the network gets the documented limitation in the error, never a silent failure. The
  locked-pool warning is a pure parser (`PoolLockRisk`) over `zfs get` output; wiring it into
  setup happens with provisioning.
- **Retention (plan 8.4).** `daily=7 weekly=4` strings, each unit once, counts 1 to 100000, mapped to
  `borg prune --keep-*`; the rule of thumb (snapshot count is nearly free, churn costs) is in the
  package documentation and the README.
- **State (plan 8.6).** One small JSON file in the state directory, written atomically, mode 0600:
  per job last attempt, last success, duration, bytes stored, snapshot name and id, result, exit
  code and a bounded sanitized excerpt of the engine error (300 bytes, no control characters). A
  failed run never erases the last success. The record is advisory: an unreadable file is replaced
  with an empty one and a warning. `strata` (home) prints the health strip beneath the snapshot
  list; `strata status` prints it alone.
- **Recovery (plan 18.2, 19).** A job whose create fails as *unreachable* is recovered once: wait
  for the destination, clear stale locks (only locks of dead local owners, ADR 0004), delete that
  job's `*.checkpoint` partial snapshots, retry. A job whose paths are all missing (unmounted drive)
  is skipped with a warning and recorded; a job with some missing paths runs with the rest and
  warns. An active `borgfs` mount is reported before the run. A newest snapshot more than two
  minutes in this machine's future warns about clock skew.
- **Adapter additions.** `Prune`, `Compact`, `CheckRepository`, `DeleteArchive` and create options
  for compression, excludes and exclusion markers; archive globs are escaped so a job name can never
  widen a retention match.
- **Limits recorded.** Scheduling shipped in 0.6.0 (ADR 0016); `strata run` with no PATH runs jobs, with PATH it
  stays the ad hoc backup of 0.1.0. A background run that dies leaves its partial snapshot until the
  next attempt of that job, which discards it only after an unreachable retry; a general
  "partial snapshot sweep" at the start of every run is a deliberate non-goal (borg checkpoints are
  also resumable data).
- **Interruption and time limits.** The run record is saved after every job, so Ctrl-C keeps the
  work already done. Hooks run under a 15 minute limit and the wake relay under 30 seconds
  (`ConnectTimeout=10`), so a stuck helper cannot hold the run lock.
