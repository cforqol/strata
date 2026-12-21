<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# Roadmap

Mirrors GitHub milestones. Each milestone is a bare `X.Y.Z` branch.

| Milestone | Phase | Theme | Tickets |
| --- | --- | --- | --- |
| 0.1.0 | 0 | Adapter, direct core, minimal run/list/cat | 1-8 |
| 0.2.0 | 1 | Selectors, ls, get, teaching errors, config, init, machine output (usable tool) | 9-17, 46 |
| 0.3.0 | 2 | Index, find, history, restore drill | 18-24 |
| 0.4.0 | 3 | Jobs, retention, availability and wake, state, exit codes | 25-30, 49 |
| 0.5.0 | 4 | Interactive shell | 31 |
| 0.6.0 | 5 | Scheduling, diagnose, verification cadence, notifications | 32-35 |
| 0.7.0 | 6 | add/rm, forget, purge with safety snapshot, append-only choice, provisioning | 36-40 |
| 1.0.0 | 7 | Mount, packaging, docs, security review, CI hardening | 41-45 |
| 1.0.1 | 8 | Hardening after review: extraction and temp-folder safety, index permissions, purge and key-export fixes, selector bounds, release workflow and CI pinning, docs | 56-65 |

| 1.0.2 | 9 | Hardening after the 1.0.1 review: foreign SQLite safety, sanitized errors, exact-host stale locks, test isolation, non-unix build, config trust check, borg safety env, failure-injection tests, docs | 73-79 |
| 1.0.3 | 10 | Small hardening: notification escaping, sanitized key path, bounded passphrase command output, deadline reporting | 80 |
| 1.0.4 | 11 | Hardening and maintenance: init order, shared atomic writes, staged authorized_keys, overlay trust, borg 1.2/1.4 CI, compare, wake, reindex | 83-92 |
| 1.0.5 | 12 | Polish: compare hint, configuration warnings everywhere, init retry hint | 94-97 |
| 1.0.6 | 99 | Toolchain: Go 1.26, sqlite 1.64.0, x/sys 0.51.0 | 99 |

Ticket numbers 47, 48 and 50-55 were milestone or pull request numbers or unused, and 66 was the 1.0.1 pull request; no ticket carries them.

Plan ambiguities resolved: phase 7 "packagin" read as packaging; section 9.3 heading damage read
as "Purge choreography"; "Wake relay ... send the om" read as "send the magic packet from".
