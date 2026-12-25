# Fixture contracts

Rust sources for the golden Wasm files in `../wasm/` (CLAUDE.md §5.4).
`scripts/build-fixtures.sh` builds them. The `.wasm` outputs are committed, so
Go builds and CI's test jobs never need Rust.

## Rebuilding the fixtures

The build runs in a container image so that it does not depend on what the
host has installed (#322). `Dockerfile` in this directory defines it:

- the base image is `rust:1.98.1-slim-bookworm`, pinned by its multi-arch
  index digest
  (`sha256:ff521445a372125ed4f76e1453a1f8098f2d05332d1601d30db1c1f62757e730`,
  read from Docker Hub on 20 December 2026), which brings the Rust in
  `rust-toolchain.toml`;
- `wasm32v1-none` is added by rustup, which checks it against the 1.98.1
  manifest;
- stellar-cli 28.0.0 and Go 1.27.5 are downloaded and checked against the
  SHA-256 sums GitHub and go.dev publish for those files (amd64 and arm64)
  before they are unpacked. A changed file fails the image build.

To rebuild, with Docker installed:

```sh
./scripts/build-fixtures.sh    # or: make fixtures
git diff --stat testdata/wasm  # empty when nothing in testdata/contracts changed
```

The script builds the image (it needs no build context), then runs itself in
the image with the checkout mounted at `/work` and your uid, so the files it
writes are yours. It replaces the `.wasm` files and `../wasm/SHA256SUMS`.

`./scripts/build-fixtures.sh --host` skips the image and uses the host's
rustup, stellar-cli 28.0.0 and Go, as before the image existed.

The `fixtures` workflow (`.github/workflows/fixtures.yml`) runs the same
script on every change to these sources, to `../wasm/`, or to the script, and
fails unless every rebuilt file is byte-identical to the committed one. It
uploads what it built as the `fixtures-wasm` artifact, so a contributor
without Docker can see the bytes CI produced for a new fixture.

To change a version, edit `Dockerfile` (and `rust-toolchain.toml` for Rust,
`STELLAR_CLI_VERSION` in the script for stellar-cli), take the new digest or
checksums from the publisher, rebuild, and commit the new `.wasm` files
together with the change.

## Versions used

Recorded on 2026-10-07, when the first committed `.wasm` files were built.
Fixtures added since (2026-11-23) were built with the same versions, and
rebuilding left every earlier hash in `../wasm/SHA256SUMS` unchanged.

| Tool | Version | Pinned in |
| --- | --- | --- |
| Rust | 1.98.1 (target `wasm32v1-none`) | `rust-toolchain.toml` |
| soroban-sdk | 28.0.0 (latest stable on crates.io) | `Cargo.toml` (`=28.0.0`) |
| soroban-token-sdk | 28.0.0 | `Cargo.toml` (`=28.0.0`) |
| stellar-cli | 28.0.0 (`300aaf69`) | `scripts/build-fixtures.sh` |

soroban-sdk 28 refuses a plain `cargo build`; it must be built with
`stellar contract build` (stellar-cli v25.2.0 or later). The CLI writes its
own version into each Wasm's meta as `cliver`. A different CLI therefore
changes the bytes, so the script refuses to run with any other version.

Building twice with these versions gives identical bytes; `../wasm/SHA256SUMS`
lists the expected hashes.

## Conformance recordings

`scripts/record-conformance.sh` runs two other SEP-47 readers on every
fixture here and on every meta vector, and writes their output to
`../conformance/`. `pkg/sepmeta`'s `TestConformanceWithStellarCLIAndPythonSDK`
compares against those files, so `go test` never needs either tool. The
script refuses any other version of these tools:

| Tool | Version | Pinned in |
| --- | --- | --- |
| stellar-cli | 30.0.1 (`f2a7b741`), passed as `$STELLAR_CLI` | `scripts/record-conformance.sh` |
| stellar-sdk (Python) | 17.0.1, installed by `uv` for the run | `scripts/record-conformance.sh` |
| Python | 3.13 (3.13.18 at the last recording, 29 November 2026) | `scripts/record-conformance.sh` |

These were the latest releases on 2026-11-25, when the recordings were
made. stellar-cli 30.0.1 is passed by path because the fixture build needs
28.0.0 on `PATH`. Both CLI versions gave byte-identical recordings. The
macOS arm64 release archive's sha256
(`53e126c7be4ec096809a44cececdc7dee5131f261f3c8b85bdafb98053556d55`)
matched the digest GitHub publishes for the v30.0.1 asset.
`../conformance/VERSIONS.json` records the versions of the last run.

## Fixtures

| Wasm | Source | Contents |
| --- | --- | --- |
| `token_full_sep.wasm` | `token_full_sep/` | All 10 SEP-41 functions, `transfer.to: MuxedAddress`; `sep=41`. A working token for testnet and soroban-guard. |
| `token_full_legacy.wasm` | `token_full_legacy/` | All 10 SEP-41 functions, `transfer.to: Address`; no `sep` meta. |
| `token_partial.wasm` | `token_partial/` | No `burn` or `burn_from`; `sep=41`. Uses the same storage as `token_full_sep`, so a deployed `token_full_sep` can upgrade to it. |
| `token_memo_sep44.wasm` | `token_memo_sep44/` | `token_full_sep` plus `transfer_memo(from, to, amount, memo: u64)`; `sep=41,44`. The fixture for `rules/sep-0044.json`. |
| `not_token.wasm` | `not_token/` | `hello`, `add`, `version`; `sep=41` (a false claim). |
| `multi_sep.wasm` | `multi_sep/` | `contractmeta!` in two modules: `sep=41` and `sep=40`, as two meta entries. |
| `no_meta.wasm` | `no_meta/` | Source declares `sep=41`; the script then removes the whole `contractmetav0` section. Spec intact (`ping`). |
| `truncated.wasm` | derived | `token_full_sep.wasm` cut halfway through its `contractmetav0` payload. |
| `oracle_sep40.wasm` | `oracle_sep40/` | The 7 SEP-40 `PriceFeedTrait` functions with its `PriceData` struct and `Asset` union; `sep=40`. The only fixture whose SEP functions use user-defined types (`udt:Asset`, `Option<udt:PriceData>`, `Option<Vec<udt:PriceData>>`). |
| `nft_sep50.wasm` | `nft_sep50/` | All 11 SEP-50 `NonFungibleToken` functions, `TokenID` and `Balance` as `u32`; `sep=50`. |
| `nft_sep50_partial.wasm` | `nft_sep50_partial/` | `nft_sep50` without `approve_for_all` (10 of 11); `sep=50`. For partial-match tests. |
| `nft_sep50_v2.wasm` | `nft_sep50_v2/` | The 11 SEP-50 functions and all six SEP-50 v0.2.0 events in 0.2.0's layouts (`approve` and `approve_for_all` as maps, new `metadata` and `batch_metadata`); `sep=50`. Self-contained, so no 0.1.0 event shape reaches its spec. Event matcher: `match` 6/6. |
| `vault_sep56_bad_events.wasm` | `vault_sep56_bad_events/` | SEP-56's `deposit` without its `from` topic and `withdraw` with vec data instead of a map; `sep=56`. Only `deposit` and `withdraw`, which publish the events. Event matcher: `mismatch` 0/2 (`types`, `data_format`). |
| `vault_sep56.wasm` | `vault_sep56/` | The 17 SEP-56 `TokenizedVault` functions plus all 10 SEP-41 functions for the share token; `sep=41,56`. |
| `token_wrong_output.wasm` | `token_wrong_output/` | SEP-41 surface, `balance` returns `u128`. Matcher: `partial` 9/10, `balance` mismatched (`types`). |
| `token_swapped_args.wasm` | `token_swapped_args/` | SEP-41 surface, `transfer(from, amount, to)`. Matcher: `partial` 9/10, `transfer` mismatched (`types`). |
| `token_duplicate_fn.wasm` | `token_duplicate_fn/` | SEP-41 surface plus a second `balance` spec entry (`-> u64`) from another module. Matcher: `partial` 9/10, `balance` mismatched (`duplicate`). |
| `token_renamed_params.wasm` | `token_renamed_params/` | SEP-41 surface, every parameter renamed, every type correct. Matcher: `match` 10/10, which shows names are never compared. |

`common/` holds the token logic the SEP-41 fixtures share. It has no
`contractmeta!`, so every `sep` entry comes from the fixture's own source.

`token_full_sep`, `token_full_legacy` and `token_partial` also export
`__constructor(admin, decimals, name, symbol)`, `mint` and `upgrade`. These
are admin-gated and not part of SEP-41; they exist so the tokens can be
deployed, funded and upgraded on testnet (CLAUDE.md §7 step 28). The matcher
ignores functions not in a rule file.

Besides `sep`, every fixture carries the meta that the toolchain adds itself:
`rsver`, `rssdkver`, `rssdk_spec_shaking` and `cliver`.

## SEP sources

Each fixture copies its functions and types from the SEP text in
stellar/stellar-protocol at commit `7a502f4a4ebdc9b6a8c2abf2509e74f8a385b77d`
(read 2026-11-23). The fixture's source comment cites it too.

| Fixture | SEP text |
| --- | --- |
| `oracle_sep40` | `ecosystem/sep-0040.md`, Version 0.1.0, Updated 2023-05-13 |
| `nft_sep50`, `nft_sep50_partial` | `ecosystem/sep-0050.md`, Version 0.1.0, Updated 2025-03-10 |
| `nft_sep50_v2` | `ecosystem/sep-0050.md`, Version 0.2.0, Updated 2026-12-11, read at commit `347763fe47` on 2026-12-20 |
| `vault_sep56_bad_events` | `ecosystem/sep-0056.md`, Version 0.1.2, Updated 2026-11-16, read at commit `23d0cd3daa` on 2026-12-20 (deliberately wrong events) |
| `vault_sep56` | `ecosystem/sep-0056.md`, Version 0.1.2, Updated 2026-11-16 (Final Comment Period) |

**SEP-40.** The SEP writes `PriceData` and `Asset` without `pub` or derives.
The fixture adds both so the contract compiles; neither changes the spec
entries. Price reporting is out of scope for SEP-40, so `__constructor` and
an admin-gated `set_price` are extra.

**SEP-50.** `TokenID` and `Balance` are left generic ("should be an unsigned
integer"); the fixture uses `u32`, as OpenZeppelin's Stellar NFT library
does. The contract signatures spell out `u32` because the SDK spec generator
turns a Rust type alias into a reference to an undefined user type (the
build warns "type 'TokenID' ... is not defined in the spec"), and
`TestNFTFixtureHasNoUndefinedTypes` guards this. SEP-50 marks no function
optional. The trait doc for `approve` and the SEP's Events section give
different event layouts; the fixture follows the Events section. Events do
not appear in `Functions` output or affect the matcher. `__constructor` and
`mint` are extra.

**SEP-56 and SEP-41.** SEP-56 declares `trait TokenizedVault: TokenInterface`
and says the vault "must also comply with SEP-41". The vault's shares are
therefore a SEP-41 token issued by the vault contract itself: `balance`,
`transfer`, `approve` and the rest operate on shares, and `query_asset`
names the separate SEP-41 contract that holds the underlying asset. That is
why the fixture declares `41,56` and why the SEP-41 matcher reports it as a
`match`. The share-token functions come from `common/`. Two differences from
the token fixtures follow from the SEP:

- SEP-56 defines `mint(shares, receiver, from, operator) -> i128`, so the
  vault has no admin `mint`; shares come only from `deposit` and `mint`.
- `burn` and `burn_from` also lower `total_supply`, which SEP-41 does not
  define but SEP-56 does.

## Negative token fixtures

`token_wrong_output`, `token_swapped_args`, `token_duplicate_fn` and
`token_renamed_params` are matcher edge cases. Each exports exactly the 10
SEP-41 functions and nothing else (no constructor or admin functions; they
are not meant to be deployed), declares `sep=41`, and differs from a match
in exactly one way, so that one difference is the only thing the matcher can
be reacting to.

`token_duplicate_fn` cannot export `balance` twice: the linker rejects a
duplicate symbol. Its second entry comes from `#[contractspecfn]` on a
trait in another module, which writes spec entries without exports, as an
interface crate does. stellar-cli 28.0.0 warns "spec entry 'balance' is
defined more than once" while building it; that warning is expected.
