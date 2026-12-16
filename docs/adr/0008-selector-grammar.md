<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# 8. Snapshot selector grammar

Status: accepted

Grammar (plan 6), parsed by `core.ParseSelector`, resolved by `Selector.Pick`:

| Text | Meaning |
| --- | --- |
| omitted, `@latest` | newest snapshot (job-scoped when `Env.Scope` is set) |
| `@2024-11-20` | newest snapshot at or before the **end** of that day in the local zone |
| `@2024-11-20T15:04[:05]` | newest at or before that local clock time; RFC 3339 with zone also accepted |
| `@~3d` | newest at or before now minus 3 days; units `m h d w mo y` (calendar arithmetic for `d w mo y`) |
| `@NAME`, `NAME`, `@=NAME` | exact snapshot name; `@=` forces a name that looks like a date, `latest` or a span |

Interpretations of ambiguity in the plan:
- "At or before that date" is read as inclusive of the whole local day, so a snapshot taken at
  22:30 local on the 20th satisfies `@2024-11-20` even when that is the 21st in UTC.
- A bare `~` unit `m` means minutes; months are `mo` (the plan does not list units).
- Text without `@` is an exact name so `-s NAME` keeps working from 0.1.0.
- Snapshots are stored and compared in UTC; only date parsing and display use the local zone.
- Failure errors are typed (`ErrBadSelector`, `ErrNoSnapshot`); a miss before the first snapshot
  names the earliest one to teach (plan 7.5). Selector text is bounded to 4096 bytes and a native
  fuzz test plus a brute-force property test guard the parser and resolver.
