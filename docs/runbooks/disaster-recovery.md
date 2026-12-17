<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# Disaster recovery: the client disk is gone

Target: under one hour from a working machine to a verified restore ([ADR 0010](../adr/0010-init-setup.md)).

## What must survive the client, and nothing else

| Item | Where to keep it |
| --- | --- |
| The passphrase | Password manager and on paper |
| Server address, account, repository path | Written down |
| The repository key export (see below) | Offline media |

If you cannot name these three things you do not have a backup. `strata init` prints them.

### The key export

- `repokey` (the default, `--encryption repokey-blake2`): the key lives inside the repository, protected
  by the passphrase. The export protects you if the repository itself is damaged or lost.
- `keyfile`: the key lives only on the client (borg's config directory). If the client disk is gone,
  the repository cannot be decrypted without the export, so it must be kept.

Create it with `strata init --export-key FILE` (a new file, mode 0600) or `borg key export`, and move
it to offline media.

## Procedure

1. Fetch the passphrase from its stored location.
2. Install strata on the new machine: one executable, plus `borg` (1.2 or newer 1.x). Verify the
   download against `SHA256SUMS` from the release page.
3. Point strata at the repository, no configuration needed:
   `strata --repo ssh://borg@nas.lan/./laptop list`. For an encrypted repository put the passphrase in
   a file with mode 0600 and pass `--passphrase-file FILE` (or set `STRATA_PASSPHRASE_FILE`). strata
   runs borg with no terminal input and never passes a passphrase through the environment, so borg
   cannot ask.
4. Confirm the repository opens and lists snapshots. Stop here if it does not: the problem is the
   passphrase or the network, not the data. `strata diagnose` names the likely cause.
5. Pick the snapshot nearest the loss: `strata list`, or `strata ls -s @2024-11-20`.
6. Restore into a scratch folder, never over a running system: `strata get -s @latest docs ~/restore`.
   For a whole tree use `strata mount DIR` and copy with ordinary tools, then `strata unmount DIR`.
7. Verify a sample with `strata drill`, then restore everything.
8. Re-create the configuration for the existing repository (no `--create-repo`; that would try to
   create it again):
   `strata init --host nas.lan --user borg --repo-path ./laptop --passphrase-file ~/.config/strata/pass --protect ~/Documents --history append-only`
   (for a local repository omit `--host` and `--user`). Add `--export-key FILE` if you want a fresh key
   export. Then run `strata schedule install`, and confirm one new snapshot succeeds with `strata run`
   and `strata status`.

## If the search index is missing

Nothing to do. The index is disposable and rebuilds itself; `strata index --rebuild` forces it.
The only other file strata keeps that is not in the repository is your overlay (`overlay.toml`,
plain text) and `state.json` (derived; deleting it loses only run history).

## After a purge or forget that went wrong

The storage snapshot taken before the change is the way back: roll the dataset back on the server
(for ZFS, `zfs rollback`). Borg then refuses the repository ("cache is newer than repository") until
this machine forgets two things about it:

- the borg cache directory of the repository, `~/.cache/borg/<repository-id>`;
- the manifest-time file in the repository's security record, `~/.config/borg/security/<repository-id>/manifest-timestamp`.

strata deletes exactly these two items on the machine that ran the purge (the rest of the security
record, the repository location and key type, is kept so borg does not ask about a "relocated"
repository). Every other machine that uses the repository must delete them by hand. The paths follow
`BORG_CACHE_DIR`, `BORG_SECURITY_DIR`, `BORG_CONFIG_DIR`, `BORG_BASE_DIR` and the XDG variables when
set. See [ADR 0018](../adr/0018-purge-forget-and-history-choice.md) and FAIL-005.
