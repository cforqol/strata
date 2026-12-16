<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# 9. Configuration format and strict loader

Status: accepted

- **Format: TOML** (library: github.com/pelletier/go-toml/v2, pure Go, MIT). Plan 10.3 demands
  rejecting duplicate keys, explicit types instead of implicit inference, and exact file and line
  in errors. TOML types are explicit (the YAML "no" becomes a boolean problem does not exist),
  duplicate keys are a syntax error, and the library reports row and column for syntax, type
  and unknown-key errors. Rejected: YAML (implicit typing, duplicate-key handling varies),
  JSON (no comments, which the plan relies on to keep hand-written files readable).
- Unknown keys are errors (typos must not be silent). Semantic errors (bad host, relative path,
  duplicate job name ...) are located by scanning the source for the key inside its table.
- Only `~` and `~/` are expanded; `~user` and environment variables are not (no surprises).
  Paths must end up absolute.
- Host, user and wake relay are validated so they can never start with `-` (ssh option
  injection); hook and passphrase commands are argument lists, never shell strings.
- Local repositories: no `host`, no `user`, absolute `repo_path` (browsing a local repo needs no
  server; the plan lists host as required, interpreted as required for remote destinations).
- Remote repository URL: `ssh://user@host[:port]/abs` or `/./relative` (borg convention).
- Overlay (`$XDG_STATE_HOME/strata/overlay.toml`) is merged at load: per job `include` and
  `exclude` are appended, de-duplicated, never reordered. The tool writes it (0.7.0); the main
  file is written once by `strata init` and never again.
- Retention string syntax is validated loosely here (`daily=7 weekly=4`); the full parser
  lands in 0.4.0 (ticket 28). Default retention `daily=7 weekly=4 monthly=6`, compression `zstd,3`.
- Errors are `*config.Error` (`errors.Is(err, config.ErrConfig)`), mapped to exit code 4.
- `internal/config` is imported by frontend and policy only; core and adapter must not import
  it (principle 1: the core works with no configuration), enforced by `internal/arch`.
