# Changelog

## Unreleased

- Add the merge gate (`.github/workflows/merge-gate.yml`, `scripts/mergegate`).
  It posts an `auto-merge` status on open pull requests and merges one with a
  merge commit once every check passed and an approver in
  `.github/merge-gate.json` approved: a review on the head commit, or a bare
  `/approve` written after the head commit and its first check run. Changes to
  `.github/` or the gate are never merged automatically. No
  `pull_request_target`. CI gains `merge-gate-self-test`, and `security` gains
  `malware-scan` (ClamAV, with a retrying install and signature download).
  `test-macos` still runs on every pull request but never blocks the gate.
  See MAINTAINING.md, "Merge gate".
- `sync` no longer stops when a load-balanced RPC routes `getLedgers` to a
  node a ledger or two behind the one that answered `getLatestLedger`. The
  node's `-32600` answer is marked `ingest.ErrLedgerOutOfRange`; the loop
  logs `rpc node behind the tip`, waits a second and rechecks the window, up
  to five times in a row, and writes nothing meanwhile. A real retention gap
  is still `ErrRetentionGap`, and other RPC errors are not retried. This was
  the nightly `follow-testnet` failure of 17 and 23 December 2026.
- Add `sep47idx watch`: follows `GET /v1/events/upgrades` of a running server and
  prints each upgrade with what its claims did (declared SEPs added or removed,
  inferred status changes), reconnecting with `Last-Event-ID` so a dropped
  connection resumes after the last ledger seen. `--contract`, `--sep`,
  `--since`, `--max-events` and `--json`; Ctrl-C and SIGTERM exit 0. The client's
  SSE parser now handles an event split across reads (#284).
- Add the SEP-44 rule file (`rules/sep-0044.json`, sep44-v0.2.1): the
  `transfer_memo(Address, Address, i128, u64)` function, requiring SEP-41. Its
  `source` records the SEP text version, the commit it was diffed against and
  the date. No golden Wasm fixture is committed for it: see `docs/rule-files.md` (#241, partly).
- Add `sep47idx rules list | check FILE | try FILE WASM`: list the loaded rule files
  with their SHA-256, validate a file the way the loader does with the line,
  column and field path of the first defect, and run the matcher with a candidate
  file against a local Wasm, offline (#244). `match.CheckRuleFile` returns the
  position; `ParseRuleFile` errors are unchanged.
- Add `scripts/loadtest`, a standard-library load generator that replays a request
  mix against `sep47idx serve` and prints p50, p95 and p99 per route, and
  `make loadtest`, which builds the 1M-claim fixture and runs it. The recorded
  run is in `docs/query-benchmark.md` (#278).
- Fix the build of `main`: a merge left `internal/api/server.go` without a closing
  brace and `snapshot_test.go` with a duplicated line.
- Add `sep47idx completion bash|zsh|fish`. The script is built from the
  command table and each command's own flag set, completes every command and
  flag plus the values of `--network`, `--tier` and `--kind`, and is tested by
  sourcing it in bash and fish. Installation for each shell is in
  `docs/cli.md` (#280).
- Every failure path honours `--json`: the remaining `errorf` paths and flag
  syntax errors now go through the JSON error writer with a catalogued code.
  `health` gains `--json` and the `unhealthy` code; invalid config values are
  `bad_request` (`config.ErrInvalidValue`) instead of `internal`. A test
  drives every command into an error with `--json` (#281).
- `docs/cli.md`'s help listing and flag tables are generated from the binary
  by `make cli-docs`, and `TestCLIDocsMatchTheBinary` fails on a missing,
  extra or changed command or flag. The drift it found is fixed, including
  sections for `backup`, `health`, `migrate` and `seed` (#282).
- `inspect` takes several files and directories (walked for `.wasm` files up
  to `--max-depth`, default 8) and writes one JSON object per file with
  `--json` or `--ndjson`. `--require-match` checks every file and the failure
  lists each failing path. The `inspect-sep` action gains a multi-file mode
  with a job-summary table and per-file annotations (#283).
- Add `GET /v1/stats/history`: the adoption trend that `phase0` recorded for the
  network, from the report committed with the build (`report/<network>-trend.json`,
  or the summary as a single run). Each run keeps its method, parser version and
  ruleset versions, and runs with different methods are in separate series. A
  SEP's `inferred` is null when the run loaded no rule file for it. The response
  has no `ETag`, and takes no parameter but `network` (#274).
- Add `matched_version` to `GET /v1/contracts` and `--matched-version` to
  `query`: on the inferred tier, keep contracts whose newest implemented version of
  a SEP is the one given, so `implements=41&matched_version=sep41-v0.5.2` finds the
  tokens that accept `MuxedAddress`. The value must be a version a loaded rule file
  has. Migration 0010 stores the version with each verdict
  (`interface_matches.matched_version`), written by `sync` and filled in or corrected
  by `sync --recompute`, which now reports how many it refreshed. Verdicts written
  before 0010 match no version until `--recompute` runs. Cursors issued before the
  upgrade are stale, as after any migration (#276).
- Add `sac_asset` to `GET /v1/contracts`: `native` or `CODE:ISSUER` lists the
  Stellar Asset Contracts for one asset. The value is validated (code of 1 to 12
  ASCII letters and digits, issuer a G... account strkey) before any query. An
  omitted `tier` becomes `protocol`, and any other tier is a 400. `GET /v1/stats`
  gains `sac`: live SACs split into `native`, `issued` and `unknown`, which add up
  to `adoption.LiveSAC`, and the ten issuers with the most live SACs (#275).
- Serve contract listings as CSV. `GET /v1/contracts` (and `/contracts`) and the
  contract listing of `GET /v1/wasm/{hash}` answer an `Accept` header that
  prefers `text/csv` with RFC 4180 CSV (CRLF line ends, a header row) in the
  columns of `query --csv`, which both now take from `store.ContractCSVHeader`.
  The next page is in a `Link: <...>; rel="next"` header. JSON stays the
  default: no `Accept`, `*/*` or a tie gets JSON, and bulk lookups and errors are
  always JSON. Listings carry `Vary: Accept`, and a CSV response has its own
  `ETag` (#277).
- Per-network metrics and rate limits for multi-network `serve`. Both HTTP
  metrics and the access log carry a `network` label: a served network's
  name, or `none` for requests answered before one was chosen.
  `--network-rate-limit mainnet=60,testnet=600` (also
  `SEP47IDX_NETWORK_RATE_LIMIT` and the `network-rate-limit` config-file key)
  overrides `--rate-limit` per network. Each network keeps its own per-IP
  window, and the `RateLimit-*` headers report the answering network's limit
  (#270).
- Add `GET /v1/rules`: every rule file the server loaded, with its SEP,
  `ruleset_version`, source, the SHA-256 of the file (the value stored in
  `interface_matches.rule_file_sha256`), required and optional function
  counts, and the history versions shipped with it. Published as
  `docs/schemas/rules.schema.json`, in OpenAPI and `docs/api.md`, and in
  `pkg/client` as `GetRules` (#271).
- Filter `GET /v1/events/upgrades` with `contract` (up to 100 contract IDs)
  and `sep` (SEP numbers whose declared or inferred status the upgrade
  changes). Filters are validated before the stream starts and apply to a
  stream resumed with `Last-Event-ID`. A page of events no longer ends partway
  through a ledger, so resuming after the last `id` never skips the rest of
  that ledger. `pkg/client` gains `UpgradesStreamFiltered` (#273).
- `serve` from a read-only data directory is now tested: with sync running, a
  reader with no write access follows every batch. With no writer and no
  `-wal` file it fails with `wal_unavailable` (`store.ErrReadOnlyNoWAL`),
  which `--wait-for-db` retries. The systemd serve unit uses `ReadOnlyPaths=`
  (#272).
- Add `GET /v1/networks`, which lists every network a server serves with its
  passphrase, last synced ledger and parser version. It takes no parameters,
  works without `network` on a multi-network server, and reads only the stores
  (#332).
- Add `--csv` and `--markdown` to `sep47idx gap`. Both carry the inferred
  label and the ruleset version in every row (#333).
- Show `live_until_ledger` and the current version's creating transaction and
  source account in `sep47idx contract`, in human and `--json` output; unknown
  values are `unknown` or `null` (#334).
- Add a 95% Wilson interval for the testnet by-hash declaration rate
  (`wilson95_by_hash`) beside the by-contract one in the summary JSON and
  `ADOPTION.md` (#335).
- Add `sync --until-ledger N`: stop after committing ledger N and exit 0. The
  last batch is trimmed so nothing past N is written. It cannot be combined with
  `--follow` or `--stop-ledger`, and N must not be below `last_ledger` (#337).
- `sync`, `backup` and `phase0` now handle SIGTERM as well as SIGINT. A signalled
  `sync` stops with its index consistent and exits 0 (#338).
- Migration 0011 indexes `contract_versions (from_ledger, contract_id)`, which
  the upgrade stream reads by range (#336).
- Raise the `pkg/client` coverage threshold to 85% (#339).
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
  generated error catalog (`docs/errors.md`) lists every code and sentinel, and a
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

- `sync`, `serve` and `phase0` accept `--rpc-url` several times, or a comma
  separated `SEP47IDX_RPC_URL`, and fail over between providers in the order
  given. A provider on the wrong network is dropped with a logged reason;
  `phase0` uses the pool too, and `doctor` reports each provider's health as
  `rpc[1]`, `rpc[2]` ... followed by an `rpc` summary (#252).
- `live_until_ledger` now follows TTL extensions that arrive without an
  instance change in the same ledger, in the same batch transaction, so
  `expiring_before` no longer reports contracts that were already extended
  (#249).
- The analysis cross-checks the contract spec against the Wasm export
  section. A spec function the module does not export is not counted by the
  inferred tier; both difference lists are recorded on the analysis result.
  `pkg/sepmeta.ReadExports` reads only the export section, under the same
  limits as custom sections, with a fuzz target (#235).
- SQLite cache size, mmap size, busy timeout and WAL autocheckpoint are
  configurable on `sync` and `serve` by flag and `SEP47IDX_SQLITE_*`
  variable, validated at startup. Read-only connections never receive the
  checkpoint setting. Defaults and measurements are in
  `docs/sync-benchmark.md` and `docs/query-benchmark.md` (#267).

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
