#!/usr/bin/env bash
# Publish one docs version to the gh-pages branch with mike. Run from the root
# of the checkout whose docs are published (main for "dev", a release tag for
# its version). .github/workflows/docs.yml calls it; run it locally without
# --push to try a publish against a local gh-pages branch.
#
#   scripts/docs-publish.sh [--push] TOOLING_DIR VERSION TITLE [TAG]
#
# TOOLING_DIR holds docs/overrides from the commit that defines versioned
# docs, so a tag cut before them (v0.1.0) still gets the picker and banner.
# TAG, when set, is the release tag; the newest non-pre-release tag also
# takes the "latest" alias, which is the site's default. Until a release has
# it, the default is "dev".
set -euo pipefail
push=()
if [[ "${1:-}" == "--push" ]]; then
  push=(--push)
  shift
fi
if [[ $# -lt 3 || $# -gt 4 ]]; then
  echo "usage: $0 [--push] TOOLING_DIR VERSION TITLE [TAG]" >&2
  exit 2
fi
tooling="$1" version="$2" title="$3" tag="${4:-}"

if [[ ! -d docs/overrides ]]; then
  cp -R "$tooling/docs/overrides" docs/overrides
fi
# INHERIT merges the picker settings into this checkout's own mkdocs.yml,
# which keeps its nav and strict: true.
cfg="mkdocs.versioned.yml"
cat > "$cfg" <<'YML'
INHERIT: mkdocs.yml
theme:
  custom_dir: docs/overrides
exclude_docs: |
  overrides/
extra:
  version:
    provider: mike
    default: latest
    alias: true
YML
trap 'rm -f "$cfg"' EXIT

aliases=()
if [[ -n "$tag" && "$tag" != *-* ]]; then
  newest="$(git tag --list 'v*.*.*' | grep -v -- - | sort -V | tail -1)"
  if [[ "$tag" == "$newest" ]]; then
    aliases=(latest)
  fi
fi
mike deploy --config-file "$cfg" ${push[@]+"${push[@]}"} --update-aliases --title "$title" "$version" ${aliases[@]+"${aliases[@]}"}
if mike list --config-file "$cfg" --json | python3 -c \
    'import json,sys; sys.exit(0 if any("latest" in v["aliases"] for v in json.load(sys.stdin)) else 1)'; then
  mike set-default --config-file "$cfg" ${push[@]+"${push[@]}"} latest
else
  mike set-default --config-file "$cfg" ${push[@]+"${push[@]}"} dev
fi
mike list --config-file "$cfg"
