<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# 19. Remote provisioning

Status: accepted

Plan 11. `strata provision --admin USER@HOST --dataset-root DS --client NAME --pubkey-file FILE`.

- **Administrator, not backup key.** The backup key is restricted to the repository service, so it
  cannot create datasets or accounts. Provisioning uses a separate administrator ssh target
  (`--admin`, later `storage_admin` in the configuration) and runs plain argv commands through it. Every
  word that reaches the remote shell is validated first (dataset, account, client, paths, borg path,
  calendar); file contents (authorized_keys, the snapshot script, the unit files) travel on standard
  input and are never put on a command line.
- **Layout (11.1).** One dataset per client, `DATASET-ROOT/NAME`, so a rollback (ADR 0018) affects only
  that client, created with lz4, 1M records and no atime (borg data is already compressed and
  encrypted; large records suit its large segment files). The repository lives in `repo/` beneath it.
- **Restricted key (11.2).** The dedicated account's `authorized_keys` holds exactly one entry:
  `command="borg serve --restrict-to-path <repo> [--append-only]",restrict <key>`. `restrict` switches off
  pty, port, agent and X11 forwarding and user rc files; the forced command allows nothing but the
  repository service inside the path. Public keys carrying their own options, several keys, odd key
  types or odd comments are refused before anything runs. `--history` (default from the configuration,
  else append-only) decides the `--append-only` flag (ADR 0018).
- **Overwrites, never follows links.** The account's `authorized_keys` is dedicated to strata and is
  rewritten to exactly one entry (another key the administrator added there is removed; use a second
  account for that). Because the writes run as administrator, provisioning refuses when `.ssh` or
  `authorized_keys` is a symbolic link.
- **Snapshot timer.** A systemd timer runs a small script (installed as
  `/usr/local/sbin/strata-snapshot-NAME`) that takes `strata-auto-<UTC time>` storage snapshots and removes
  only its own that are older than `--storage-retention` (default 400 days). Snapshots with other names
  (the pre-purge safety snapshots, manual ones) and other datasets are never touched; a test runs the
  real script against a stub `zfs` to prove it.
- **Retention rule (11.3).** The storage retention must be strictly longer than the longest horizon of the
  engine retention across the configured jobs (hourly as hours, daily as days, weekly as 7 days, monthly
  as 31 days, yearly as 366 days; the default retention when none is configured). Otherwise provisioning
  refuses before contacting the server.
- **Verification pass.** After setup each step is checked and reported: dataset, repository owner, the
  installed key entry matching the restricted form, timer active, the timer's job really taking a
  *new* snapshot (it is run once and the snapshot list compared before and after), and, with
  `--identity`, that the key logs in but cannot open a shell (a command that a shell would answer is
  refused or silent). A login failure (ssh status 255, permission denied) proves nothing and fails the
  check. Any failed check fails the run with the exact names.
- **Idempotent, config untouched.** A second run reuses the dataset and account and rewrites the key and
  timer files to the expected content. The configuration file is never edited; the command prints the
  `[destination]` lines to paste.
- **Limits.** ZFS and systemd servers only; the account must be creatable with `useradd`. Credentials and
  passphrases are never involved: only the public key is read.
