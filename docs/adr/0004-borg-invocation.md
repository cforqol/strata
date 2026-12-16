<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# 4. Borg invocation: argv only, JSON output, supported versions

Status: accepted

- Borg is run with `execve` and an explicit argv; no shell is ever used. Positional
  arguments follow `--`, and archive paths are passed as `pp:` (path-prefix) patterns
  so quotes, spaces, `$`, backticks, newlines, globs and `re:`-style prefixes in names
  are never interpreted. Verified against real borg in integration tests.
- Output is machine-readable: `borg list --json` (archives) and `--json-lines` (entries),
  with `--log-json` on stderr. Every record passes one validation chokepoint.
- The adapter forces `TZ=UTC` because borg prints naive local timestamps; they are parsed as UTC.
- Supported: borg 1.2 and newer 1.x. Borg 2.x has a different CLI and is rejected
  with a typed `unsupported-version` error. Borg 1.1 is rejected (no stable msgids/JSON log).
- Passphrases come from a 0600 file or a command and reach borg through an inherited
  pipe (`BORG_PASSPHRASE_FD=3`). `BORG_PASSPHRASE`, `BORG_PASSCOMMAND` and friends are
  stripped from the inherited environment (plan 12).
- Timeouts bound every operation; on cancel borg gets SIGTERM (so it releases its lock),
  then SIGKILL after a grace period. Idempotent reads retry only on `unreachable`,
  with bounded exponential backoff.
- Plan wording gap: "standard SQLite client" and the exact borg range are not specified;
  interpretation recorded here and in ADR 0006 (to come with the index).

## Lock handling (ticket #4)
Stale locks are cleared only for local repositories, only when every owner in
`lock.roster` is on this host and its PID is confirmed dead (signal 0), via
`borg break-lock`. Remote repositories and other hosts' locks are never cleared
(owner cannot be confirmed). PID reuse can make a dead owner look alive: this
errs on the safe side (no clear).
