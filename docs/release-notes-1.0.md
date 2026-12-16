<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# strata 1.0.0

First stable release.

## Features
- `strata mount` / `strata unmount`: expose one snapshot, or all, as a read-only filesystem; runs warn when a mount is active (#41).
- Static linux/amd64 and linux/arm64 builds with SHA256SUMS, built by a tag-triggered release workflow that checks tag == VERSION (#42, #45).
- User guide, disaster-recovery runbook, capacity and operations notes (#43).
- Fuzzing of selector, path, configuration, retention and key parsers; govulncheck in CI (#45).

## Security and privacy
- Pre-1.0 security review: docs/security-review.md (#44).

## Known issues and deferred
- Linux only; mount needs FUSE in borg; a SIGKILL during purge cannot roll back automatically; provisioning is tested against doubles, not a live server.

## Upgrade / rollback
No migration from 0.7.0.
