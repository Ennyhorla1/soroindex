#!/usr/bin/env bash
# Rebuilds the golden Wasm fixtures in testdata/wasm from testdata/contracts.
#
# By default the build runs inside the toolchain image defined by
# testdata/contracts/Dockerfile (#322): a base image pinned by digest,
# stellar-cli and Go checked against published SHA-256 sums. The script
# builds that image (it needs Docker and no build context), then runs itself
# inside it with the checkout mounted, as your uid. CI does exactly the same,
# so a local rebuild reproduces CI's bytes whatever the host has installed.
#
#   ./scripts/build-fixtures.sh          # in the pinned image (needs Docker)
#   ./scripts/build-fixtures.sh --host   # with the host's own toolchain
#
# --host needs rustup (installs the toolchain pinned in rust-toolchain.toml),
# stellar-cli at STELLAR_CLI_VERSION, and Go; it is the pre-#322 behaviour.
# Normal builds and CI's test jobs never run this; the built .wasm files are
# committed.
#
# The CLI version is checked because `stellar contract build` writes it into
# each Wasm's meta (`cliver`), so a different CLI changes the bytes.
set -euo pipefail

STELLAR_CLI_VERSION="28.0.0"
IMAGE="soroindex-fixtures:local"

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"

if [[ "${SOROINDEX_FIXTURE_BUILD:-}" != "in-container" && "${1:-}" != "--host" ]]; then
  if ! command -v docker >/dev/null 2>&1; then
    echo "build-fixtures: Docker not found; install it, or pass --host to use local tools" >&2
    exit 1
  fi
  docker build --tag "$IMAGE" - < testdata/contracts/Dockerfile
  exec docker run --rm \
    --user "$(id -u):$(id -g)" \
    --volume "$root:/work" \
    --workdir /work \
    "$IMAGE" ./scripts/build-fixtures.sh
fi

got="$(stellar --version | awk 'NR==1 {print $2}')"
if [[ "$got" != "$STELLAR_CLI_VERSION" ]]; then
  echo "build-fixtures: need stellar-cli $STELLAR_CLI_VERSION, found $got" >&2
  exit 1
fi

out="$(mktemp -d)"
trap 'rm -rf "$out"' EXIT

(cd testdata/contracts && stellar contract build --locked --out-dir "$out")

for f in token_full_sep token_full_legacy token_partial token_memo_sep44 not_token multi_sep \
  oracle_sep40 nft_sep50 nft_sep50_partial nft_sep50_v2 vault_sep56 vault_sep56_bad_events \
  token_wrong_output token_swapped_args token_duplicate_fn token_renamed_params; do
  cp "$out/$f.wasm" "testdata/wasm/$f.wasm"
done

# no_meta: same build pipeline, then the whole contractmetav0 section removed.
go run ./scripts/fixturetool strip -section contractmetav0 \
  "$out/no_meta.wasm" testdata/wasm/no_meta.wasm

# truncated: token_full_sep cut halfway through its contractmetav0 payload.
go run ./scripts/fixturetool truncate -section contractmetav0 \
  testdata/wasm/token_full_sep.wasm testdata/wasm/truncated.wasm

# sha256sum (the image, Linux) and shasum (macOS) print the same lines.
if command -v sha256sum >/dev/null 2>&1; then
  (cd testdata/wasm && sha256sum ./*.wasm > SHA256SUMS)
else
  (cd testdata/wasm && shasum -a 256 ./*.wasm > SHA256SUMS)
fi
cat testdata/wasm/SHA256SUMS
