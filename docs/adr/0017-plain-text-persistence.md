<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# 17. Plain-text persistence and the tool-owned overlay

Status: accepted

User decision, recorded: SQLite is kept **only** for the disposable search index (ADR 0013). Every
other piece of persistent data is either plain human-readable text (TOML or JSON) or can be rebuilt
from the repository.

| File | Kind | Loss means |
| --- | --- | --- |
| `config.toml` | precious, user-owned, TOML | user rewrites it; never written after `init` |
| `overlay.toml` (+ `.bak`) | precious, tool-owned, TOML | `add`/`rm` choices are lost; readable and hand-editable |
| `index.sqlite` | derived, SQLite | rebuilt lazily from the repository |
| `state.json` | derived, JSON | run history forgotten; the next run records afresh |
| `*.lock` | ephemeral | nothing |

Decisions:

- **Overlay (plan 9.1, 10.1).** `strata add` and `strata rm` edit only `overlay.toml`; the user's
  file is never modified. Merge at load time is additive (includes and exclusions, no ordering). `rm`
  of a path the main file defines adds an exclusion for it; `rm` of a path that `add` introduced just
  drops it; exclusions that come from the main file are refused with a pointer to that file.
- **Safe writes.** The new content goes to a temporary file in the same directory, is fsynced and
  renamed into place, then the directory is synced; the previous version is first copied (atomically)
  to `overlay.toml.bak`. A crash leaves the old or the new file, never half of one. Edits run under an
  exclusive advisory lock so concurrent `add` calls lose nothing. An invalid overlay stops the edit
  and is never replaced.
- **Rule for new features.** Anything persisted must be plain text or rebuildable. A test deletes the
  index and the run record and checks that every command still works
  (`TestIntegrationDeletingDerivedFilesLosesNothing`).
