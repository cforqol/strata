<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# strata 0.2.0

The usable file manager: browse any Borg repository, find where a file lives, and get it back.

## Features
- Snapshot selectors: `@latest`, `@2024-11-20`, `@2024-11-20T15:04`, `@~3d`, exact names (#9, ADR 0008).
- `strata ls` short, long, tree and `--json`, with a context line (snapshot, time, age, path),
  colour that honors NO_COLOR/TTY and narrow-terminal truncation (#10, ADR 0011).
- `strata get` (never overwrites) and `strata open` (#11).
- Teaching errors: a missing path reports the snapshot searched, earlier/later snapshots holding it
  with size and time, and the exact retrieval command (#12).
- Designed unconfigured screen, no stack traces (#13).
- Versioned machine-readable output, `schema_version` 1 (#14, docs/json-output.md).
- Strict TOML config loader with exact file:line errors and an additive overlay (#15, ADR 0009).
- `strata init`: writes the config once, optional repo creation and key export, prints the
  disaster-recovery set (#16, ADR 0010).
- Performance benchmarks and plan-15 assertions (#17, ADR 0012).
- Hardlinked files are now readable (#46).

## Fixes
- Snapshots created in the same second are ordered consistently (FAIL-003).

## Known issues and deferred
- Listing the root of a very large archive and opening a file in one take several seconds because
  borg walks all items; the index (0.3.0) removes this cost.

## Upgrade / rollback
No migration. The config file format is new in this release; `strata init` creates it.
