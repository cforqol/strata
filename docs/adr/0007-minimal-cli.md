<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# 7. Minimal CLI for 0.1.0: settings, commands, exit codes

Status: accepted

Note: this is the 0.1.0 baseline. Later ADRs extend it: selectors (0008), configuration (0009, 0010), output (0011), jobs and the full command set (0014 and after), mount (0020).

- Until the strict config loader exists (0.2.0, ticket 15) the repository comes from `--repo` or
  `STRATA_REPO` and the passphrase file from `--passphrase-file` or `STRATA_PASSPHRASE_FILE`.
  Only paths are read from the environment, never secrets (plan 12). Passphrase commands arrive
  with the config file, where argv lists avoid shell quoting.
- Commands: `list` (also the home view when a repo is set), `cat [-s SNAPSHOT] PATH`,
  `run [--name N] PATH...`. Selectors (`@latest`, dates) arrive in 0.2.0; until then `-s` takes an
  exact snapshot name and the default is the newest.
- `run` here is the minimal "create a snapshot now" of plan phase 0; jobs, retention, wake and the
  run sequence belong to the policy layer (0.4.0). It defaults to `--one-file-system` (plan 8.1).
- Exit codes follow plan 18.1 (0 ok, 1 partial, 2 unreachable, 3 repository error, 4 configuration).
  Extension: 5 means a lookup found nothing (path or snapshot absent); 130 means interrupted.
  Plan 18.1 does not cover browse commands, and a missing file is not a repository fault.
- Output is sanitized: control characters in names are shown as `?`. Machine-readable output
  and context lines are tracked in 0.2.0 (tickets 10, 14).
