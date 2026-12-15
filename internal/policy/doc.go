// SPDX-License-Identifier: AGPL-3.0-or-later

// Package policy is the layer that decides what to protect, when and how
// safely (plan 8): jobs, the nine-stage run sequence, availability and wake,
// retention strings, the local run record and recovery behaviors. It uses the
// core and the adapter; neither may import it, and it knows nothing about the
// interface (docs/adr/0002-layered-architecture.md, docs/adr/0014-policy-layer.md).
//
// Retention rule of thumb: the number of snapshots is nearly free, because
// identical data is stored once; the volume of data that changes between
// snapshots (churn) is what costs space.
package policy
