#!/usr/bin/env bash
# Regenerate docs/data-dictionary.md from a freshly migrated database and
# migrations/dictionary.json. The store test TestDataDictionary fails when the
# committed page is stale or a column has no description, so run this after
# adding a migration or editing a description.
set -euo pipefail
cd "$(dirname "$0")/.."
tmp="$(mktemp)"
trap 'rm -f "$tmp"' EXIT
go run ./scripts/datadictionary > "$tmp"
mv "$tmp" docs/data-dictionary.md
trap - EXIT
