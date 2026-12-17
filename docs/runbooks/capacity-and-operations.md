<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# Capacity, retention and wake: operating notes

## Capacity rules of thumb

| Quantity | Rule |
| --- | --- |
| Repository after the first snapshot | 0.6 to 0.9 times the source data (deduplication and compression) |
| Repository afterwards | Grows with the change rate, not the snapshot count |
| Destination reservation | 1.5 times the source data size |
| Search index | about 30 bytes per version row and 100 bytes per unique path; a laptop with 500k paths and 30 snapshots is 150 to 250 MB |

A run checks capacity (stage 3) only where it can be measured: for a local repository, from the
filesystem holding it. For a remote destination the stage is reported as skipped ("not available for
this destination"); watch the server yourself. Thresholds: a warning at 85% full, and at 95% or more
the run refuses to start (exit 3, "free space or prune first"). If the usage cannot be determined the
stage is skipped. A purge needs free space for the rewrite and refuses without it.

## Retention advice

- Engine retention (`retention` in the job) decides what the repository keeps. Remote storage
  snapshots must be kept strictly longer than the engine retention, otherwise a rollback can
  resurrect already-pruned data; `strata provision` validates this.
- Keep `append_only = true` (the default for remote repositories) unless you need `purge`. The
  trade-off: append-only protects against a compromised client deleting history, but removing a
  mistakenly backed-up secret then needs an admin on the server.
- Space is only returned after `compact`, which every run performs.

## Waking a sleeping server

- Set the server hardware address and broadcast address in the destination; strata probes, sends a
  magic packet and polls until the wake timeout, printing the elapsed time.
- Magic packets do not cross routers. A client away from the home network needs a wake relay: an
  always-on host on the server's network. Without it the run reports the server unreachable (exit 2);
  it never silently fails.
- If the storage pool needs an interactive passphrase to unlock, waking cannot make the server
  usable. Client-side encryption means the pool need not be encrypted for confidentiality.

## Mounts

An active `strata mount` holds the repository. Runs warn and may wait for the lock; `purge` and
`forget` refuse until you `strata unmount`.
