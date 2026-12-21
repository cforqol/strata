<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# strata 1.0.6

Toolchain and dependency maintenance (#99). No new commands, no schema change, no behavior change.

## Changes
- Minimum Go raised to 1.26; CI test, fuzz, perf and borg-compat jobs use Go 1.26.
- `modernc.org/sqlite` v1.64.0 and `golang.org/x/sys` v0.51.0 (with their indirect updates).

## Upgrade and rollback
No migration from 1.0.5. Building from source needs Go 1.26 or newer.
