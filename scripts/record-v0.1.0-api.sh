#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT

gh release download v0.1.0 \
  --repo Soroban-CII/soroindex \
  --pattern sep47idx_v0.1.0_linux_amd64.tar.gz \
  --pattern SHA256SUMS \
  --dir "$tmp"
(cd "$tmp" && sha256sum --check --ignore-missing SHA256SUMS)
tar -xzf "$tmp/sep47idx_v0.1.0_linux_amd64.tar.gz" -C "$tmp"

export SEP47IDX_COMPAT_FIXTURE_DIR="$tmp/fixture"
mkdir -p "$SEP47IDX_COMPAT_FIXTURE_DIR"
(cd "$root" && go test ./internal/api -run '^TestExportV010CompatibilityFixture$' -count=1)
python3 "$root/scripts/record-v0.1.0-api.py" \
  "$tmp/sep47idx" \
  "$SEP47IDX_COMPAT_FIXTURE_DIR" \
  "$root/internal/api/testdata/v0.1.0/responses.json"
