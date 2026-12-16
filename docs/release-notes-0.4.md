<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# strata 0.4.0

Backups as policy: named jobs, a safe run sequence, wake-on-LAN and a health record.

## Features
- Jobs with defaults: single-filesystem traversal, cache exclusions, the `.nobackup` exclusion
  marker, retention `daily=7 weekly=4 monthly=6`, compression `zstd,3`, pre and post hooks that are
  argument lists, never shell strings (#25, ADR 0014).
- `strata run [--job A,B]`: nine-stage run sequence (lock, probe and wake, capacity, snapshot per
  job, retention, compact, fast verification, index, record) with per-stage failure behavior and
  exit codes 0 to 4 (#26).
- Availability and wake-on-LAN: probe, magic packet to the subnet-directed broadcast, optional
  relay host, polling with elapsed time, distinct actionable timeout (#27).
- Retention strings (`daily=7 weekly=4`) mapped to prune and scoped to the job; the churn rule of
  thumb is documented (#28).
- Local run record and health strip under the snapshot list; `strata status` (#29).
- Recovery: a dropped network is recovered once (stale lock cleared, partial snapshot discarded,
  retry); unmounted drives skip the job; active borg mounts and clock skew are reported (#30).
- Foreground indexing degrades gracefully when a background indexer is busy (#49).

## Fixes
- Retention and partial-snapshot cleanup are anchored on the snapshot timestamp so one job's
  policy can never reach another job's snapshots.

## Known issues and deferred
- Capacity is measured for local repositories only; remote and ZFS datasets arrive with
  provisioning (0.7.0).
- The wake relay needs the `wakeonlan` tool on the relay host.
- Scheduling arrives in 0.6.0. Search read-consistency under a concurrent index reconcile (from #49)
  remains a low-risk follow-up.

## Upgrade / rollback
No migration. `strata run` without paths now runs the configured jobs; `strata run PATH...` is the
unchanged ad hoc backup.
