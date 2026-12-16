<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# 16. Scheduling, diagnosis, verification cadence, notifications

Status: accepted

- **Scheduling (plan 8.5).** `strata schedule install|show|remove|check` writes four systemd *user*
  units (`strata-run` and `strata-verify`, each a service and a timer); there is no daemon. Fixed
  properties: `Persistent=true` (missed runs fire at next boot), `Nice=19`, idle I/O and CPU class,
  `RandomizedDelaySec` (default 15 minutes, at least one second), and an
  `ExecCondition` that runs `strata schedule check --min-battery N` (default 20): a discharging
  battery below the threshold skips the run without failing the unit. Only the units are written;
  the configuration file is never rewritten. Exec lines are fully quoted with `%` and `$` escaped, and
  calendars are restricted to the characters of systemd calendar expressions, so no argument can end
  a unit line or start a specifier. The units pass `--config PATH` back to strata.
- **Diagnose (plan 7.1, 5.4).** `strata diagnose` is read-only and reports repository, index drift,
  each job's last attempt, each verification tier and the schedule, and prints the maintenance
  command that fixes each finding (`strata index --rebuild`, `strata verify --due`, `strata schedule
  install`). Hidden maintenance verbs are therefore surfaced exactly when relevant. Exit 3 when
  something failed.
- **Verification cadence (plan 16).** Every run already does the fast check (stage 7). `strata
  verify` adds three tiers: structure (`borg check --repository-only`, weekly), full (`--verify-data`,
  monthly) and the restore drill (weekly, the check that matters). `--due` runs what the cadence
  makes due (what the timer runs); a due full verification covers the structure check. Results are
  recorded per tier in the run record; a failing tier does not stop the others and is due again after
  24 hours (not hourly), so a persistent failure is notified daily; a successful full verification
  also records the structure check; an interrupted check is neither recorded nor reported. Prune, compact and the checks run
  without the buffered-operation timeout (they legitimately take hours; Ctrl-C governs them).
- **Notifications (plan 17).** One mechanism: success is silent; a job failure goes to the journal
  and optional desktop (`notify-send`) and webhook, once per run (one aggregated message); an
  unreachable destination alerts at most once per 6 hours; a verification failure at most once per
  day. The journal (the unit's standard error) records every occurrence. Throttle times live in the
  run record; a delivery that failed on every optional channel does not start the throttle. The
  webhook may carry a secret token, so it is validated (https, or http for localhost only), never
  printed or put in an error, requests time out and redirects are not followed.
- **Shared record.** Writers (run, verification, notifier) change only their own keys through a
  locked read-modify-write (`StateStore.Update`), so none overwrites another with a stale copy.
- **User-unit limits.** A systemd user manager has no `network-online.target`, so the units state no
  network ordering: the run probes the destination itself, a missed run fires again (`Persistent`),
  and the unreachable alert is throttled. Timers fire while logged out only with
  `loginctl enable-linger`. A long full verification holds the run lock, so a scheduled backup in that
  window is skipped until its next trigger. `schedule check` exits 255 on its own errors because
  systemd treats 1-254 as "skip this run".
- **Platforms.** The record lock is an `flock`; on non-unix platforms it is a no-op, as is the run lock.
- **Limits.** Scheduling uses systemd only; other platforms get a message. The desktop channel needs
  `notify-send`. Webhooks are a fixed JSON document.
