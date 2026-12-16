<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# 10. One-time setup (`strata init`)

Status: accepted

- Non-interactive and flag-driven so it is scriptable and testable: `--repo-path` (required),
  `--host/--user/--port` for remote destinations, `--passphrase-file`, repeated `--protect PATH`
  (creates the first job, "home"), `--create-repo [--encryption MODE]`, `--export-key FILE`.
  Interactive prompts are deliberately absent in 0.2.0; the rendered file is commented so the
  remaining options are discoverable.
- The text is generated, validated with the real loader (so init can never write a file the
  loader rejects), then created with `O_EXCL` and mode 0600: it is written once and never
  overwritten. A second `init` fails with exit code 4 and leaves the file untouched.
- The disaster-recovery set from plan 13 (passphrase, server/account/path, key export) is printed
  on every successful init together with the key-loss warning.
- `--create-repo` defaults to `repokey-blake2` and requires a passphrase source for encrypted
  modes; `--export-key` refuses to overwrite because borg would do so silently.
- The config is kept even if repository creation then fails (the user can retry with the same
  options after removing the file, or fix the cause and run `borg init` themselves).
- Remote provisioning (accounts, restricted keys, datasets) is a separate ticket (0.7.0).
