<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# 5. Typed error model

Status: accepted

The adapter returns one `*adapter.Error` with a `Kind` (auth, lock, corruption, not-found,
exists, unreachable, capacity, timeout, protocol, canceled, not-installed,
unsupported-version, unknown), the borg exit code, msgid and a bounded (512 bytes),
control-character-sanitized, passphrase-redacted excerpt. `errors.Is(err, adapter.KindAuth)`
works. Classification prefers borg's `msgid`, falling back to text matching for ssh output.
Borg exit 1 (warning) is success. This lets frontends map to plan 18.1 exit codes and
keeps authentication failures distinct from corruption (plan 18.2).
