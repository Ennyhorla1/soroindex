# Troubleshooting guide

This page lists every sentinel error and common failure mode for soroindex, with real reproductions, exact messages, and concrete fixes.

## Sentinel errors

### `ErrNotWasm` — input is not a valid Wasm v1 module

**Message:** `not a wasm v1 module`

**Reproduction:** Reading a non-Wasm file as contract Wasm.

```go
_, err := ReadCustomSections([]byte("not wasm data"), [], DefaultLimits)
```

**Fix:** Ensure the input bytes begin with the Wasm magic `\0asm` followed by version `1`. Use `ReadCustomSections` only on actual Wasm binaries, not arbitrary bytes.

---

### `ErrTruncated` — length or payload ran past the end of the input

**Message:** `truncated input`

**Reproduction:** Decoding a meta section that is cut short, e.g. a Wasm file whose custom section was stripped or corrupted.

```go
_, err := DecodeMeta(truncatedSection, DefaultLimits)
```

**Fix:** Check that the Wasm file is complete before decoding. If a section is truncated, the error will be returned — handle it gracefully rather than crashing.

---

### `ErrMalformed` — bytes are structurally invalid

**Message:** `malformed input`

**Reproduction:** Decoding an XDR `SCMetaEntry` stream with corrupted data, or a custom section with a non-UTF-8 name.

```go
_, err := DecodeMeta(malformedSection, DefaultLimits)
```

**Fix:** Validate input before decoding. If `ErrMalformed` is returned, the bytes cannot be trusted. Do not attempt recovery — the data is hostile untrusted input.

---

### `ErrLimit` — input exceeded a configured limit, with detail

**Message:** `limit exceeded: <LimitName>`

**Reproduction:** Wasm file exceeds the default 1 MiB maximum, or a custom section exceeds 256 KiB, or there are more than 10,000 sections.

```go
_, err := ReadCustomSections(wasmBytes, []string{"sep"}, Limits{MaxWasmBytes: 1024})
```

**Fix:** Increase the relevant `Limits` value if the Wasm is legitimately large, or truncate/reject oversized input. The error type `*LimitError` matches `errors.Is(err, store.ErrLimit)` — use `errors.Is` to identify which limit was exceeded.

---

### `ErrSchemaTooNew` — database was migrated by a newer binary

**Message:** `database schema is newer than this binary`

**Reproduction:** Opening a database file that was created with a newer version of soroindex.

```go
s, err := store.Open(ctx, "data/mainnet.db", store.Options{Passphrase: networkPassphrase})
```

**Fix:** Upgrade the binary to a newer version that knows the newer schema, or reset the database (delete it and re-run sync from scratch).

---

### `ErrSchemaTooOld` — database schema is older than this binary

**Message:** `database schema is older than this binary; run sync to migrate it`

**Reopening a database that was created by an older soroindex version.**

```go
s, err := store.Open(ctx, "data/mainnet.db", store.Options{Passphrase: networkPassphrase})
```

**Fix:** Run `sep47idx sync` to apply pending migrations. The binary will automatically migrate the schema on first write.

---

### `ErrNetworkMismatch` — database belongs to another network

**Message:** `database network passphrase does not match`

**Reproduction:** Opening a testnet database with a mainnet passphrase (or vice versa).

```go
s, err := store.Open(ctx, "data/testnet.db", store.Options{Passphrase: "Testbot"})
```

**Fix:** Use the correct passphrase for the database's network. The passphrase must match exactly — `Sepnet` for sepnet, `Testnet` for testnet, and the mainnet passphrase for mainnet.

---

### `ErrNotFound` — requested row does not exist

**Message:** `not found`

**Reproduction:** Querying a contract ID that has never been indexed, or a Wasm hash that is not in the database.

```go
_, err := s.Contract(context.Background(), "CZ...") // unknown contract
```

**Fix:** Validate that the contract exists in the index before querying. The API returns HTTP 404 with `{"error":{"code":"not_found","message":"not found"}}` for absent resources.

---

### `ErrReadOnlyUninitialized` — read-only store has no schema

**Message:** `database has no schema; run sync first`

**Reproduction:** Opening a database in read-only mode that has never been synced.

```go
s, err := store.Open(ctx, "data/testnet.db", store.Options{Passphrase: "Testnet", ReadOnly: true})
```

**Fix:** Run `sep47idx sync --db data/testnet.db --rpc-url <url> --start-ledger <n>` first to seed the database.

---

### `ErrSchemaTooOld` (duplicate entry — see `ErrSchemaTooOld` above) — for completeness

Already listed above. Same error, different context (read-write vs read-only open).

---

### `ErrBadQuery` — invalid public query input

**Message:** `invalid query`

**Reproduction:** Supplying an invalid contract ID format or SEP list to an API endpoint.

```bash
curl "http://localhost:8080/v1/contracts?implements=not_a_sep"
```

**Fix:** Validate query parameters before use. The API returns HTTP 400 with `{"error":{"code":"bad_request","message":"invalid query"}}` for bad input.

---

### `ErrBadCheckpoint` — invalid ledger checkpoint

**Message:** `invalid ledger checkpoint`

**Reproduction:** Supplying a corrupted or tampered ledger checkpoint value.

```go
s.SetState(ctx, store.KeyLedgerCheckpoint, "not-a-valid-checkpoint")
```

**Fix:** Ensure the checkpoint is stored in the format `<ledger>:<hash hex>`. If the checkpoint is corrupted, clear it with `sep47idx sync --recompute` or by resetting the database.

---

### `ErrUnsupportedMeta` — unsupported meta version

**Message:** `unsupported meta version`

**Reproduction:** Fetching a Wasm whose `contractmetav0` uses a version the parser does not handle.

```go
_, err := DecodeMeta(wasmSection, Limits{})
```

**Fix:** Ensure the Go toolchain and `modernc.org/sqlite` version are recent enough. The meta version must match what the Soroban toolchain emits.

---

### `ErrUnknownXDR` — ledger metadata uses XDR this build cannot decode

**Message:** `ledger metadata uses XDR this build cannot decode`

**Reproduction:** Syncing a network whose ledger format was introduced after this build's `go-stellar-sdk` version.

```go
_, err := decodeLedgerMeta(data)
```

**Fix:** Update `github.com/stellar/go-stellar-sdk` to a newer version that supports the network's protocol version. Check the go-stellar-sdk changelog for the protocol version where XDR changes land.

---

### `ErrLedgerGap` — ledgers not consecutive

**Message:** `ledgers not consecutive`

**Reproduction:** Syncing from an RPC node whose ledger history has gaps (missed ledgers).

```go
// This can happen when the RPC node is behind or has been reset.
```

**Fix:** Use `--seed` with a Hubble export, or ensure the RPC node has complete ledger history. The sync loop will exit with `ErrRetentionGap` if the resume point is older than the RPC's retained history.

---

### `ErrInvalidRules` — invalid rule file

**Message:** `invalid rule file`

**Reproduction:** Loading a rule file that fails JSON Schema validation or has malformed content.

```go
_, err := LoadRules(rules.FS) // rule file doesn't match schema
```

**Fix:** Validate the rule file against `rules/schema.json`. Ensure `ruleset_version`, `sep`, `source`, `required`, and `optional` fields are correctly formatted.

---

### `ErrUnknownNetwork` — unknown network name

**Message:** `unknown network`

**Reproduction:** Configuring a network name that is not `mainnet`, `testnet`, or `sepnet`.

```go
cfg := config.Common{Network: "unknownnet"}
```

**Fix:** Use only supported network names. Check the `--network` flag or `SEP47IDX_NETWORK` env var.

---

### `ErrNotImplemented` — claim source not implemented

**Message:** `claim source not implemented`

**Reproduction:** Attempting to use `HomeDomainSource`, which is a stub that does not implement contract discovery.

```go
_, err := homeDomainSource.Discover(ctx, wasm, contractRef)
```

**Fix:** `HomeDomainSource` is shipped as a stub with `NeedsInvocation() returning true`. It is **not** registered by default. If you need home domain resolution, implement a custom `ClaimSource` or wait for a future release.

---

## Common failure modes

### Retention gap

**Message:** `resume point is outside RPC retention; seed or backfill the index`

**Cause:** `sep47idx sync` resumes from `last_ledger + 1`, and that ledger is older than the oldest ledger the RPC node still retains. Sync exits 1 and writes nothing, so no ledger is skipped. The full line is `sep47idx sync: resume point is outside RPC retention; seed or backfill the index: last <n>, oldest <m>`.

**Fix:** Either:
- Seed the index from Hubble (BigQuery) using `scripts/hubble-export.sql`, or
- Backfill using a full archival RPC node, or
- Start a new database with `--start-ledger` at or after the oldest retained ledger

**Check:** Run `sep47idx stats --network testnet` and verify `lag` is small (under 100 ledgers). If lag is large, you have a retention gap.

**Reproduce:** [`retention-moved.json`](https://github.com/Soroban-CII/soroindex/blob/main/scripts/fakerpc/scenarios/retention-moved.json), below.

---

### Network mismatch

**Message:** `database network passphrase does not match`

**Reproduction:** Opening a testnet database with `--network mainnet`, or the reverse. Captured on 29 November 2026 from a linux/amd64 build:

```bash
$ sep47idx stats --network mainnet --db data/testnet.db
sep47idx stats: database network passphrase does not match: database is for "Test SDF Network ; September 2015", configured network is "Public Global Stellar Network ; September 2015"
```

**Fix:** Use the `--network` flag that matches the database's passphrase, or create a new database for the target network.

---

### Schema version mismatch

**Message:** `database schema is newer/older than this binary`

**Reproduction:** Running a newer binary against an older database, or an older binary against a newer database.

```bash
$ sep47idx sync --db data/mainnet.db ...
sep47idx sync: database schema is newer than this binary
# or
sep47idx sync: database schema is older than this binary; run sync to migrate it
```

**Fix:** Update the binary to a version that matches the database schema, or delete the database and re-sync from scratch.

---

### RPC on another network

**Message:** `RPC <url> serves "<passphrase>", not <network>`

**Reproduction:** Pointing `sync` at an RPC for another network. Sync calls `getNetwork` first and stops before writing. Captured on 29 November 2026 against a local testnet RPC fixture (`scripts/fakerpc`):

```bash
$ sep47idx sync --network mainnet --db data/mainnet.db --rpc-url http://127.0.0.1:18545 --start-ledger 10
sep47idx sync: RPC http://127.0.0.1:18545 serves "Test SDF Network ; September 2015", not mainnet
```

**Fix:** Point `SEP47IDX_RPC_URL` (or `--rpc-url`) at an RPC for the same network as `--network` and `--db`.

**Reproduce:** [`wrong-passphrase.json`](https://github.com/Soroban-CII/soroindex/blob/main/scripts/fakerpc/scenarios/wrong-passphrase.json), below.

---

### Rate limiting

**Message:** `request limit exceeded` (HTTP 429)

**Cause:** `serve` was started with `--rate-limit <n>` and one client IP sent more than `n` requests in a minute. The limit is off (`0`) by default. A 429 response carries `Retry-After: 60`, and successful responses carry `RateLimit-Limit`, `RateLimit-Remaining` and `RateLimit-Reset` (seconds until the window ends).

**Fix:** Wait `Retry-After` seconds before retrying, or raise `--rate-limit` on the server.

---

### Protocol decode errors

**Message:** `ledger metadata uses XDR this build cannot decode`

**Cause:** The network moved to a protocol whose ledger metadata the pinned `go-stellar-sdk` cannot decode. Sync stops before writing the batch. The error names the ledger, the protocol and the SDK version.

**Fix:** Update `github.com/stellar/go-stellar-sdk` to a version that supports the network's protocol. Check the go-stellar-sdk CHANGES for protocol version requirements.

**Reproduce:** [`protocol-undecodable.json`](https://github.com/Soroban-CII/soroindex/blob/main/scripts/fakerpc/scenarios/protocol-undecodable.json), below.

---

## Reproducing sync failures

[`scripts/fakerpc`](https://github.com/Soroban-CII/soroindex/blob/main/scripts/fakerpc) serves a scripted RPC node, and each file in [`scripts/fakerpc/scenarios`](https://github.com/Soroban-CII/soroindex/blob/main/scripts/fakerpc/scenarios) scripts one failure by method and call count. The [scenario format](https://github.com/Soroban-CII/soroindex/blob/main/scripts/fakerpc/README.md) is documented next to them. `TestSyncScenarios` runs `sync` against every scenario over real HTTP and checks the exit status, the `--json` error code and what was left in the database, so the examples below stay true.

To reproduce one, start the fake with a scenario and run the command it prints:

```bash
$ go run ./scripts/fakerpc -addr 127.0.0.1:18545 -scenario scripts/fakerpc/scenarios/retention-moved.json
$ sep47idx sync --network testnet --db retention-moved.db --rpc-url http://127.0.0.1:18545 --start-ledger 1
```

The output below was captured on 20 December 2026 from a darwin/arm64 build, one fake per scenario. Port numbers differ per run.

| Scenario | What the node does | What sync does |
| --- | --- | --- |
| [`rate-limited.json`](https://github.com/Soroban-CII/soroindex/blob/main/scripts/fakerpc/scenarios/rate-limited.json) | `getLedgers` answers 429 with `Retry-After: 1`, twice | waits 1s before each retry, finishes, exit 0 |
| [`server-errors.json`](https://github.com/Soroban-CII/soroindex/blob/main/scripts/fakerpc/scenarios/server-errors.json) | `getLatestLedger` answers 503, 503, 502 | retries with jittered backoff, finishes, exit 0 |
| [`server-errors-exhausted.json`](https://github.com/Soroban-CII/soroindex/blob/main/scripts/fakerpc/scenarios/server-errors-exhausted.json) | `getNetwork` answers 503 on every call | stops after six attempts, exit 1, `rpc_unavailable`, no database created |
| [`timeouts.json`](https://github.com/Soroban-CII/soroindex/blob/main/scripts/fakerpc/scenarios/timeouts.json) | two `getLedgers` responses take 5s, with `--rpc-timeout 250ms` | each attempt times out and is retried, exit 0 |
| [`retention-moved.json`](https://github.com/Soroban-CII/soroindex/blob/main/scripts/fakerpc/scenarios/retention-moved.json) | prunes ledgers below 300 after sync commits 1..200 | keeps 1..200, will not skip 201..299, exit 1, `retention_gap` |
| [`protocol-upgrade.json`](https://github.com/Soroban-CII/soroindex/blob/main/scripts/fakerpc/scenarios/protocol-upgrade.json) | upgrades from protocol 22 to 23 at ledger 6 | logs the change, records `last_protocol` 23, exit 0 |
| [`protocol-undecodable.json`](https://github.com/Soroban-CII/soroindex/blob/main/scripts/fakerpc/scenarios/protocol-undecodable.json) | upgrades to protocol 99 at ledger 201, with metadata the pinned SDK cannot decode | keeps 1..200, writes nothing of the next batch, exit 1 |
| [`wrong-passphrase.json`](https://github.com/Soroban-CII/soroindex/blob/main/scripts/fakerpc/scenarios/wrong-passphrase.json) | serves mainnet | stops before opening the database, exit 1, `network_mismatch` |
| [`rpc-error.json`](https://github.com/Soroban-CII/soroindex/blob/main/scripts/fakerpc/scenarios/rpc-error.json) | answers the batch fetch with JSON-RPC error -32603 | does not retry it, writes no ledger, exit 1, `internal` |

The retries show in the JSON log on stderr. From `rate-limited.json`, the wait is the server's `Retry-After` (in nanoseconds):

```text
"msg":"rpc retry","method":"getLedgers","attempt":1,"wait":1000000000,"err":"rpc http error: status 429"
"msg":"rpc retry","method":"getLedgers","attempt":2,"wait":1000000000,"err":"rpc http error: status 429"
```

From `timeouts.json`:

```text
"msg":"rpc retry","method":"getLedgers","attempt":1,"wait":143716797,"err":"Post \"http://127.0.0.1:18553\": context deadline exceeded"
```

From `protocol-upgrade.json`:

```text
"msg":"protocol change","ledger":6,"from_protocol":22,"to_protocol":23
```

The final lines of the failing scenarios:

```text
# server-errors-exhausted.json
sep47idx sync: getNetwork: getNetwork: rpc http error: status 503
# retention-moved.json
sep47idx sync: resume point is outside RPC retention; seed or backfill the index: last 200, oldest 300
# protocol-undecodable.json
sep47idx sync: ledger metadata uses XDR this build cannot decode: ledger 201, protocol 99: upgrade github.com/stellar/go-stellar-sdk (pinned v0.8.0) to a version that supports protocol 99: union LedgerCloseMeta has invalid V (int32) switch value '99'
# wrong-passphrase.json
sep47idx sync: RPC http://127.0.0.1:18554 serves "Public Global Stellar Network ; September 2015", not testnet
# rpc-error.json
sep47idx sync: getLedgers from 1: getLedgers: rpc error -32603: scripted internal error
```

---

## Error catalog

Every CLI failure has a stable code. The [CLI error catalog](errors.md) is generated from `internal/clierr`, so it always matches the binary: it lists each code, its exit status and the sentinel error it maps from. The HTTP API uses the codes `not_found`, `bad_request`, `rate_limited` and `internal`, in `{"error":{"code":"...","message":"..."}}`.

`/v1/health` reports `lag` (`latest_ledger - last_ledger`). A lag that keeps growing means sync is stopped or slower than the network. Read the sync log for the reason.

---

**Need more help?** Open a GitHub issue or ask on the Stellar developer community.