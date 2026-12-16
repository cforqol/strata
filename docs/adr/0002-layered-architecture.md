<!-- SPDX-License-Identifier: AGPL-3.0-or-later -->
# 2. Layered architecture: adapter, core, policy, frontend

Status: accepted

Four layers with a strict dependency direction: frontend -> policy -> core -> adapter.
`internal/core` must not depend on `internal/policy`, and policy is optional; an
automated architectural test enforces this. The core is a complete file manager
over any Borg repository with no configuration.
