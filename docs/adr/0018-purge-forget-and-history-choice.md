<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# 18. Purge, forget and the history choice

Status: accepted

Plan 9.2 to 9.4. Decisions:

- **History choice at setup (9.4).** `strata init --history append-only|purgeable` records
  `append_only` in the configuration and prints the trade-off in plain words (gain, cost,
  recommendation). Default: append-only when the repository is remote, purgeable when local (append-only
  is a server property; a local directory has no server to enforce it). `append_only = true` makes
  `purge` and `forget` refuse before touching anything, with a message naming the setting. The
  setting records what the server enforces (the restricted key of ADR 0019 carries `--append-only`
  accordingly); strata does not try to detect it.
- **One safety net for every destructive rewrite.** `strata forget SNAPSHOT` (exactly one snapshot) and
  `strata purge PATH` (a path from every snapshot) share the choreography of plan 9.3. The storage
  layer is an interface (`policy.Storage`); the shipped implementation drives ZFS locally or over an
  administrator ssh target (`storage_admin`, defaulting to the destination host), because the
  backup key is deliberately restricted to the repository service and cannot snapshot. Names reaching a
  remote shell are validated against a conservative alphabet. Without a configured dataset both
  commands refuse; `--no-safety-snapshot` is the explicit, discouraged opt-out.
- **Rollback scope.** A rollback restores the whole dataset, so `dataset` must name this client's own
  dataset (provisioning creates one per client), never a parent shared with other clients.
- **Fixed order for purge:** safety snapshot, free-space check (storage numbers, or the local
  filesystem), identification (the index's `Versions`, which falls through to the repository for
  unindexed snapshots, then every candidate verified against the repository), `borg recreate` per
  affected snapshot with a path-prefix exclusion, compact, structural check plus a proof the path is gone
  from every rewritten snapshot, index refresh, retention of the safety snapshot. The grace period
  (`safety_snapshot_retention`, default 30 days) is derived from the snapshot's own name
  (`strata-prepurge-<UTC time>`), so nothing extra is persisted (ADR 0017); expired ones are removed at the
  end of the next purge or forget.
- **Failure and interrupt.** Any failure once data may have changed rolls the dataset back to the safety
  snapshot using a context detached from cancellation, so Ctrl-C also ends in a usable repository.
  Rolling a repository back in time makes borg refuse it ("cache is newer than repository"); strata
  then drops its own cache directory and the manifest-time record for that repository (not the location
  record), found by the repository id read before anything changed. If the rollback itself fails the
  error says so and names the snapshot to restore by hand.
- **Confirmation.** The user restates the path (or snapshot name): `--confirm VALUE`, else one line from
  standard input after a prompt. No answer means no purge. `--dry-run` lists the affected snapshots only.
- **Refusals.** In use or mounted, append-only, no safety net, path `/`, `.`, `..`, NUL or newline.
  "In use" is two checks: any borg mount in the kernel table (source `borgfs`, filesystem type `fuse` or `fuse.borgfs`; borg names every mount `borgfs`,
  so the repository behind it cannot be identified and any borg mount counts), and, for a local
  repository, a live owner in the repository's lock roster (a running backup or a `borg mount` holds
  it). Remote repositories cannot be inspected; borg's own lock then makes the rewrite fail, which rolls
  back. The check runs before the lock is taken, so a `borg mount` started in the instants after it is
  not seen; borg's own lock makes the rewrite fail and roll back in that case. The index is scrubbed (rows removed, file
  vacuumed) so a purged path name does not linger in it.
- **No concurrent writer.** Purge and forget hold the local run lock for their whole duration and refuse
  when a run holds it: a backup written between the safety snapshot and a rollback would be discarded
  with it. The dataset must belong to one repository (provisioning creates one per client); backups
  from other machines into the same dataset would be lost by a rollback too.
- **Honest limits.** SIGINT, SIGTERM and SIGHUP (a closed terminal, unless the process was started with nohup) cancel and roll back; SIGKILL or a
  power cut cannot: the error text of the next command and the safety snapshot's name in the storage
  snapshot list are then the way back. Other machines that use the same repository are not reset after
  a rollback: borg there reports "cache is newer than repository" until its cache directory and the
  manifest-time file of the repository in its security directory are deleted. Reversibility is only through the storage snapshot (plan 9.2). Paths containing a
  newline cannot be purged (borg's pattern syntax is line based). Mount detection covers Linux.
