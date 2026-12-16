<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# 15. The interactive shell

Status: accepted

Plan 7.2 names the shell as the first of three navigation tiers: persistent location and time
coordinates in the prompt, directory navigation, snapshot switching, tab completion and
retrieval. Decisions:

- **Built on the discrete commands.** `strata shell` keeps a current snapshot and folder and
  dispatches `ls`, `cat`, `get`, `open`, `history` and `find` to the same code the one-shot
  commands use, after pinning the snapshot (`-s NAME`) and resolving path arguments against the
  folder. There is one implementation of every operation; the shell adds navigation state only.
- **Coordinates always on screen.** The prompt reads
  `strata [SNAPSHOT  TIME, AGE] /folder> `: time and place together, as the plan requires.
  Hostile names are sanitized before they reach the terminal. Colour follows the same rules as the
  rest of the tool (NO_COLOR, TTY).
- **Navigation.** `cd` (relative, absolute, `..`, `-`, no argument for the top) is lexical and can
  never leave the snapshot: `..` stops at the top, and the folder is verified in the repository
  (missing and not-a-directory errors use the same teaching messages as `ls`). `snap SEL` switches
  with the ordinary selector grammar; if the folder does not exist in the new snapshot the nearest
  existing parent is used and the user is told. `older` and `newer` step through time.
- **Words, not a shell language.** Tokens follow shell quoting (single quotes literal, double
  quotes and backslash escape) so awkward names work, but nothing is ever expanded: no globbing,
  variables, pipes or command substitution. The input is data, never code.
- **Own line editor, no dependency.** Editing (cursor keys, Home/End, Delete, Ctrl-A/E/U/K/L),
  history (Up/Down), Ctrl-C abandoning the line and Ctrl-D leaving are implemented in about 250
  lines over a byte stream, and the terminal goes into raw mode only while a line is edited
  (`golang.org/x/sys/unix`, already in the module graph through the SQLite driver), so command
  output keeps ordinary newline handling and a crash cannot leave the terminal raw. Where raw
  mode is unavailable, or input is a pipe or file, the shell reads plain lines without a prompt,
  which makes it scriptable (`strata shell < commands`).
- **Tab completion** is context aware: command names; flags of `ls` and `find`; folders (`cd`) and
  files (`ls`, `cat`, `get`, `open`, `history`), read from the repository for the current snapshot
  and escaped so the completed word tokenizes back to the real name; snapshot names and selectors
  for `snap`. A unique match is inserted, several extend to their common prefix, and a second Tab
  lists them. Hidden names only when a dot was typed. The second argument of `get` is a local
  destination and is not completed.
- **Hardening from QA.** A path that would begin with `-` is passed as `./-x` so it can never be
  read as a flag; `--` is honoured and the words after it are resolved like any path; names are
  sanitized (C0, DEL and C1 controls) in the prompt and listings and names containing controls are
  never offered by completion; completion understands quotes (`cat "my f<Tab>`); Ctrl-C while a
  command runs cancels that command only (the session takes over SIGINT, the terminal being
  raw at the prompt); raw mode is restored with `defer`; the editor repaints wrapped lines and wide
  characters using the terminal's real width; a script returns the status of its last failing
  command.
- **Known limits.** A lone Esc key waits for the next key (no timeout disambiguation); wide-character
  width uses a built-in table rather than a full Unicode database.
- **Not included.** Mounting is the third tier and shipped in 1.0.0 as a separate command (ADR 0020); file contents are not searched
  (plan 7.3); the shell has no job control, aliases or startup files.
