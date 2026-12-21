# Changelog

## Unreleased

- Send `Cache-Control` on responses: `public, max-age` on index reads
  (`serve --cache-max-age`, default 10s) and `no-store` on health, the upgrade
  stream, metrics and errors. Cacheable responses name their network in
  `X-Index-Network` (#345).
- Add `sep47idx config check FILE`, which validates a config file as `serve` or
  `sync` would and prints the effective settings with secrets redacted, without
  opening a database or the network. Config file errors now give the line and
  column (#346).
- Verify the systemd units in the self-hosting guide in CI, and test that the
  binary accepts their flags (#344).
- Fix multi-network `serve` rejecting its own `--rpc-url
  mainnet=<url>,testnet=<url>` form as an invalid URL at startup.
- Rename the deprecation policy's documentation nav entry to its page title (#347).
- Add `TestSyncSurvivesSIGKILL` (build tag `killresume`, `make kill-resume`),
  run nightly by the `integration` workflow. It builds `sep47idx` and
  `scripts/fakerpc`, kills `sync` with SIGKILL at 50 or more random moments
  chosen from a logged seed, restarts it until it finishes, and checks every
  table equals an uninterrupted run. `scripts/fakerpc` gains an `activity`
  scenario field that puts Wasm uploads, contract creations, upgrades, Stellar
  Asset Contracts and executable references in its ledgers, and logs the
  address it bound, so `-addr 127.0.0.1:0` works (#321).
- Add events to the SEP-50 and SEP-56 rule files, quoted from each SEP's
  Events section. SEP-50 moves to v0.2.0 (`sep50-v0.2.0`): `transfer`, `mint`
  and the new `metadata` carry a single value, `approve`, `approve_for_all` and
  the new `batch_metadata` a map. SEP-56 gains `deposit` and `withdraw`
  (`sep56-v0.1.2-r1`). Event rules take an optional `data_format`; an event with
  the right types in another layout is mismatched with reason `data_format`.
  New fixtures `nft_sep50_v2` (match) and `vault_sep56_bad_events` (mismatch).
  `--recompute` now recomputes a Wasm for every rule file whose version moved:
  it used to skip a Wasm for every SEP after the first one it was stale for
  (#320).
- Build the golden Wasm fixtures in a container image:
  `testdata/contracts/Dockerfile` pins `rust:1.98.1-slim-bookworm` by digest
  and checks stellar-cli 28.0.0 and Go 1.27.5 against their published SHA-256
  sums. `scripts/build-fixtures.sh` builds the image and runs in it (`--host`
  keeps the old local-tools path), and the `fixtures` workflow does the same,
  fails unless every rebuilt file is byte-identical, and uploads what it built
  (#322).
- Weight the testnet sample's strata in the by-contract declare rate and its
  95% Wilson interval. Every stratum gives the same quota whatever its size, so
  the pooled rate over-represented quiet strata. A simulation
  (`TestSampleIntervalCoverage`) showed the old interval covering the true rate
  in only 57.8% of runs when the rate differed between strata of unequal size.
  Each sampled contract is now weighted by the contracts its stratum is
  estimated to hold, and the interval is taken at Kish's effective sample
  size; across nine simulated populations it covers the true rate in 94.0% to
  100.0% of runs. The summary gains `declares_any.by_contract_weighted` and
  per-stratum ledger and contract counts under `sample`. The committed
  2026-10-07 testnet report is unchanged until the next run (#323).
- Add `sep47idx diff <hashA> <hashB>`, which compares two stored Wasm: metadata
  keys, declared SEPs and anomalies, functions added, removed or changed, and the
  inferred verdict for each SEP. It reads only stored data, and `--json` sorts
  every list so two runs print identical bytes. A hash the index does not hold
  exits 2. A Wasm with a spec section but no stored signatures is reported as
  needing a re-fetch, not as having lost its functions (#118).
- Make the parser and XDR limits configurable: `--max-wasm-bytes` (1MiB,
  hard cap 64MiB), `--max-section-bytes` (256KiB, capped by the module size),
  `--max-sections` (10000, capped by what a module of that size can hold),
  `--max-xdr-depth` (500, hard cap 1500, the pinned decoder's own maximum) and
  `--max-xdr-base64-bytes` (64MiB, hard cap 256MiB, the largest RPC response
  body the client reads), each with a `SEP47IDX_*` variable and a size suffix
  such as `4MiB`. Values are validated at startup, before any network call or
  untrusted byte, and a zero is rejected rather than treated as a default. The
  limits each sync ran with are stored in `sync_state` and reported by
  `sep47idx stats`; `/v1/stats` is unchanged. Defaults are unchanged, so
  shipped behaviour is the same (#139).
- Add a 24-hour testnet soak (`soak.yml`), weekly and on dispatch, as five
  chained 4h48m segments because a GitHub-hosted job is cancelled at 6 hours.
  Each segment resumes the previous segment's index, records lag and RSS as
  JSONL, and uploads its samples, report and log even when it fails. Lag is
  judged across the whole chain; memory growth only within a segment, since
  each segment is a fresh process. `TestFollowTestnet30Minutes` now takes its
  duration and thresholds from `SEP47IDX_SOAK_*`, so there is one follow test
  and not two: with nothing set it keeps the nightly 30-minute run and its
  original pass/fail conditions, and only `SEP47IDX_SOAK_ENFORCE` turns a
  threshold verdict into a failure. No 24-hour run has been dispatched yet
  (#138).

- Add a conformance suite against stellar-cli 30.0.1 and the Python
  stellar-sdk 17.0.1. `scripts/record-conformance.sh` records both tools'
  output for every fixture and vector under `testdata/conformance/`, and
  `TestConformanceWithStellarCLIAndPythonSDK` checks `pkg/sepmeta` against
  it. The eight intentional differences are listed in `docs/how-it-works.md` (#63).
- Add structure-aware fuzz targets `FuzzDecodeSpecStructured` and
  `FuzzDecodeMetaStructured`, which build valid spec and meta streams from
  fuzzer choices and check decode, re-encode, `Functions` and truncation
  invariants. `DecodeMeta` and `DecodeSpec` now report nesting past
  `MaxXDRDepth` as `ErrLimit` rather than `ErrMalformed`, and no longer
  misreport a cut entry as malformed under a small `MaxXDRDepth`, a bug the
  new spec target found (#64).
- Add `sepmeta.ReadCustomSectionsAt`, which reads custom sections from an
  `io.ReaderAt` without loading the module. It returns exactly what
  `ReadCustomSections` returns for the same bytes, checked by a differential
  test over every fixture and inside `FuzzReadCustomSections`. On a 1 MiB
  module it allocates the requested payloads plus under 16 KiB (#62).
- Publish the container image as a linux/amd64 and linux/arm64 index, smoke-tested
  per platform before push, with the index digest recorded (#50).
- Version contract cursors and stamp them with the schema version, a ruleset
  digest and a checksum. A cursor from another version returns a 400 telling the
  client to restart paging; a tampered one returns `invalid cursor` (#107).
- Add a strong `ETag` to every successful `/v1` GET and answer a matching
  `If-None-Match` with 304 (#104).
- Assign each API request an `X-Request-ID`, write one structured access log line
  per request, and add `serve --metrics` for a Prometheus-text `/metrics` (#105).
- Give every CLI failure a stable code, an exit status and a JSON form
  (`{"error":{"code":...,"message":...}}` on stderr) matching the API. The
  generated [error catalog](docs/errors.md) lists every code and sentinel, and a
  test fails when a new sentinel has no mapping (#121).
- Add `sep47idx gap --outreach`, which groups the inferred undeclared gap by
  Wasm hash and prints the contracts, the exact `contractmeta!` line and a
  reviewed pull-request body as Markdown or JSON (#122).
- Rank the Wasm hashes that the most contracts run in `ADOPTION.md`, with their
  declared SEPs, SEP-41 interface status and share of measured contracts. This
  explains the gap between the by-hash and by-contract rates: one mainnet hash
  runs 125,628 of 141,977 measured contracts (#125).
- Record the `rsver`, `rssdkver` and `cliver` distribution in `ADOPTION.md` from
  stored metadata, weighted by unique hash and by contract, through the new
  `phase0 --record-toolchains <db>` step (#124).

- Report which SEP-41 version a Wasm's interface implements. `rules/history/` adds
  SEP-41 v0.1.0 and v0.3.0, each citing its stellar-protocol commit. Matches carry
  `matched_version` in the API and in the `wasm`, `contract` and `inspect` output.
  Stored statuses are unchanged (#78).
- Refuse to sync after a testnet reset with `ErrNetworkReset`, before writing
  anything. Each batch stores a `ledger_checkpoint` hash, and sync compares it
  with the RPC. A stored ledger more than 17,280 ledgers ahead of the RPC tip
  also counts as a reset (#79).
- Store the protocol version of the last indexed ledger (`last_protocol`), log
  protocol changes, and report the protocol in `stats`, `/v1/stats` and
  `/v1/health`. Metadata the pinned SDK cannot decode now stops sync with
  `ErrUnknownXDR`, naming the ledger, the protocol and the SDK version (#80).
- Fetch and parse Wasm on a bounded pool sized by `--rpc-concurrency`, and prepare
  seed batches in parallel. Commits stay in order, one transaction per batch.
  Seeding 2,000 contracts through a fake RPC with 100 ms per call went from
  1.55 s to 0.46 s (#81).
- `stats --lag` reads the RPC's network and latest ledger, refuses a provider
  on another network, and reports latest_ledger and lag in JSON plus a "Sync:"
  line in text. An RPC behind the index is an error, not a negative or wrapped
  lag. (#153)
- Under each "Inferred SEP-N" line, `sep47idx wasm` now prints function names
  and signatures for missing and mismatched functions, so a contract author
  can see what to fix without rerunning with --json. (#153)
- `.github/workflows/release.yml` adds a tag-triggered release workflow that
  builds static archives, verifies checksums, builds a GHCR image and creates a
  draft release for maintainer review. (#153)
- New CLI and API tests cover sync retention-gap detection, wasm human output
  fix lines, contract history across several upgrades, and snapshot every API
  endpoint against fixture data. (#153)

- Add `GET /v1/contracts?ids=...`, a bulk lookup of up to 100 contract IDs that
  reports unknown IDs in `not_found` and charges the rate limit per 10 IDs (#114).
- Add `sep47idx inspect <file.wasm>`, which runs the indexer's analysis on a local
  file with no database or RPC, with `--json` and `--require-match` (#115).
- Add `GET /v1/stats/toolchains`, the `rsver`, `rssdkver` and `cliver`
  distribution with declaration and SEP-41 match rates by hash and by contract (#113).
- Snapshot every API endpoint over a fixture index built from recorded ledgers
  and the golden Wasm, and generate the docs/api.md fixture examples from them (#112).
- Fix `sep47idx wasm` printing a memory address instead of the anomaly code on
  declaration lines.

- Build with Go 1.27.4 for GO-2026-6859 (net/http `MaxBytesReader` header race in
  the HTTP/1 server), reported by the security workflow on 16 November 2026.

## v0.1.0 — 9 November 2026

Released from commit `3abe5a3`. The release candidate was first cut on 9 October 2026.

- Decode Protocol 30 ledgers. Testnet moved to Protocol 30 (CAP-0088
  millisecond close times), and from ledger 5,620,968 incremental sync stopped
  on `'3' is not a valid StellarValueType`. go-stellar-sdk is now v0.8.0, which
  adds the `SIGNED_MS` and `EMPTY_TX_SET_MS` header arms. A regression test
  decodes recorded testnet ledgers carrying both arms.
- Update the transitive `klauspost/compress` dependency to v1.20.3 for
  GO-2026-6865. No 1.18 release has the fix.
- Parse SEP-47 metadata and SEP-48 interface specifications without executing Wasm.
- Infer SEP-41 interfaces using reviewed versioned rules; keep declared, inferred,
  protocol and deferred verified evidence separate.
- Seed and synchronize SQLite indexes with atomic resume, retention-gap detection,
  archival, upgrades and CAP-85 reference fan-out.
- Query the index through the read-only HTTP API and CLI, with keyset pagination,
  JSON/CSV output and optional per-IP request limiting.
- Page through the inferred undeclared gap with bounded reads and resumable
  cursors, preserving ruleset and parser provenance.
- Recover testnet sampling when RPC retention advances, with bounded retries
  and explicit reporting of expired planned ledger ranges.
- Provide static linux/darwin amd64/arm64 builds and a non-root distroless Dockerfile.
- Record the dated mainnet adoption census and real testnet validation evidence.
- Use Go 1.27.3 and the patched compression dependency; enable security and nightly
  testnet integration workflows. The compiler patch was refreshed on 26 October
  2026 to address GO-2026-6809 before publication.

The GitHub release carries the four static archives, `SHA256SUMS` and
`BUILD.json`. No container image, hosted API or verifier run is published. The
deployed-fixture live upgrade check was waived; offline tests cover upgrade
behavior.
