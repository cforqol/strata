#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later
# Reproducible static builds for linux/amd64 and linux/arm64, with SHA256SUMS.
set -euo pipefail
out="${1:-dist}"
cd "$(dirname "$0")/.."
version="$(tr -d '[:space:]' < internal/version/VERSION)"
commit="$(git rev-parse --short HEAD 2>/dev/null || echo unknown)"
rm -rf "$out"
mkdir -p "$out"
for arch in amd64 arm64; do
  name="strata-${version}-linux-${arch}"
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath \
    -ldflags "-s -w -X github.com/cforqol/strata/internal/version.Commit=${commit}" \
    -o "$out/$name" ./cmd/strata
done
(cd "$out" && sha256sum strata-* > SHA256SUMS)
echo "built $version into $out"
