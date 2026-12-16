<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# strata 0.6.0

Unattended and trustworthy: scheduling, diagnosis, verification and notifications.

## Features
- `strata schedule install|show|remove`: systemd user timers (no daemon) that are persistent, run at
  idle priority, add a random delay and skip below a battery threshold; the
  configuration file is never rewritten (#32, ADR 0016).
- `strata diagnose`: read-only health check across repository, index drift, jobs, verification and
  schedule, naming the maintenance command that fixes each finding (#33).
- `strata verify`: weekly structure check, monthly full verification, weekly restore drill, run by
  cadence with `--due` (#34).
- Notifications: journal always, optional desktop and webhook; unreachable alerts once per 6 hours,
  verification failure once per day, success silent; the webhook address is never printed (#35).

## Known issues and deferred
- Scheduling is systemd only; user timers need `loginctl enable-linger` to fire while logged out. The desktop channel needs `notify-send`.

## Upgrade / rollback
No migration. New optional `[notify]` configuration table (`desktop`, `webhook`). Remove the schedule
with `strata schedule remove`.
