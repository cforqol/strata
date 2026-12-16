<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# Disaster recovery: the client disk is gone

Target: under one hour from a working machine to a verified restore (plan section 13).

## What must survive the client, and nothing else

| Item | Where to keep it |
| --- | --- |
| The passphrase | Password manager and on paper |
| Server address, account, repository path | Written down |
| The repository key export, if the key is stored in the repository | Offline media |

If you cannot name these three things you do not have a backup. `strata init` prints them.

## Procedure

1. Fetch the passphrase from its stored location.
2. Install strata on the new machine: one executable, plus `borg` (1.2 or newer 1.x). Verify the
   download against `SHA256SUMS` from the release page.
3. Point strata at the repository, no configuration needed:
   `strata --repo ssh://borg@nas.lan/./laptop list` (put the passphrase in a file with mode 0600 and
   use `STRATA_PASSPHRASE_FILE`, or let borg ask).
4. Confirm the repository opens and lists snapshots. Stop here if it does not: the problem is the
   passphrase or the network, not the data. `strata diagnose` names the likely cause.
5. Pick the snapshot nearest the loss: `strata list`, or `strata ls -s @2024-11-20`.
6. Restore into a scratch folder, never over a running system: `strata get -s @latest docs ~/restore`.
   For a whole tree use `strata mount DIR` and copy with ordinary tools, then `strata unmount DIR`.
7. Verify a sample with `strata drill`, then restore everything.
8. Re-create the configuration with `strata init`, run `strata schedule install`, and confirm one new
   snapshot succeeds with `strata run` and `strata status`.

## If the search index is missing

Nothing to do. The index is disposable and rebuilds itself; `strata index --rebuild` forces it.
The only other file strata keeps that is not in the repository is your overlay (`overlay.toml`,
plain text) and `state.json` (derived; deleting it loses only run history).

## After a purge or forget that went wrong

The storage snapshot taken before the change is the way back: roll the dataset back on the server
(for ZFS, `zfs rollback`), then on every machine that uses the repository clear the borg cache
(`~/.cache/borg`). See ADR 0018.
