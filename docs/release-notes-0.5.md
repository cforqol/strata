<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# strata 0.5.0

The file-manager experience: an interactive shell.

## Features
- `strata shell`: a session whose prompt always shows the snapshot, its time and age, and the
  current folder; `cd`, `ls`, `pwd`, `snap SEL`, `older`/`newer`, `snaps`, `cat`, `get`, `open`,
  `find`, `history`; relative paths, quoted names, history and Tab completion of commands, flags,
  folders, files and snapshots (#31, ADR 0015).
- Scriptable: `strata shell < commands` reads plain lines without a prompt.

## Known issues and deferred
- No globbing, pipes or aliases (by design). Mount is the third navigation tier and is planned for a later milestone.

## Upgrade / rollback
No migration. New dependency in the module graph: golang.org/x/sys (already used by the SQLite driver).
