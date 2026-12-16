<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# strata 0.7.0

Changing what is protected, and rewriting history safely.

## Features
- `strata add` / `strata rm`: protect or stop protecting a path from the next snapshot on. Changes live in a
  plain-text `overlay.toml` (atomic write, previous version kept as `.bak`); your configuration file is never
  modified (#36, ADR 0017).
- `strata forget SNAPSHOT`: delete exactly one snapshot, behind a storage snapshot, after you restate its name (#37).
- `strata purge PATH`: remove a path from every snapshot with the fixed 8-step procedure: safety snapshot,
  space check, verified identification, rewrite, compact, integrity check and proof the path is gone, index
  scrub, grace-period retention. Any failure or interrupt restores the safety snapshot; `--dry-run` previews (#38, ADR 0018).
- Append-only versus purgeable is chosen at setup (`strata init --history`), with the trade-off stated (#39).
- `strata provision`: sets up a ZFS and systemd backup server over ssh with a per-client dataset, a dedicated
  account whose key may only run the repository service, a storage snapshot timer and a verification pass; the
  storage retention must exceed the engine retention (#40, ADR 0019).
- Persistence rule: SQLite only for the disposable index; everything else is plain text or rebuildable, with a test that deletes every derived file (ADR 0017).

## Security and privacy
- Purge and forget refuse while a run, mount or other holder uses the repository, hold the run lock throughout, and refuse without a safety net unless explicitly opted out.
- Purged path names are scrubbed from the index file.
- Every word sent to a remote shell is validated; file contents travel on stdin; provisioning refuses symlinked key files.

## Known issues and deferred
- Reversibility is only through the storage snapshot; ZFS is the only storage layer. Mount detection is Linux only.
- SIGKILL or a power cut during a purge cannot roll back automatically; other machines using the same repository must clear their borg cache after a rollback.
- Provisioning is tested against doubles, not a live server.

## Upgrade / rollback
No migration. New optional configuration keys `append_only` and `storage_admin`; for a remote repository
`append_only` defaults to true, so purge stays unavailable until you set it to false.
