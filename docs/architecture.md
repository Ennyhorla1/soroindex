# Architecture

These diagrams follow the implementation: ledger batches enter through RPC
(or a data-lake export seeds the index), ingest prepares and applies changes,
and the API and CLI read the same SQLite index.

## Components

![Architecture: the RPC pool and the data-lake source feed sync and ingest, which use sepmeta, claims and match and write the SQLite index; the HTTP API, the CLI and multi-network serve read it.](assets/architecture/data-flow.svg)

The diagram follows the light or dark setting of your system. Every box names
the package that owns it:

| Component | Package | What it owns |
| --- | --- | --- |
| RPC pool | `internal/rpc` | The JSON-RPC client (`getNetwork`, `getLatestLedger`, `getLedgers`, `getLedgerEntries`) and `Pool` in `pool.go`: an ordered list of URLs where later URLs are failover candidates. A provider whose network passphrase differs is removed from the pool for good (`ErrPassphraseMismatch`). |
| Data-lake source | `internal/ingest` | `DataLakeSource` in `datalake.go` reads a Hubble-format CSV export (`scripts/hubble-export.sql`) and implements `BackfillSource`, so a new index can be seeded without replaying history. |
| Sync loop | `internal/sync` | `loop.go` reads `getLedgers` in batches, hands each to ingest and advances `last_ledger` in the batch's transaction. `--follow` keeps polling the tip. |
| Ingest | `internal/ingest` | Turns ledger changes into facts (`changes.go`, `apply.go`), fetches and verifies Wasm (`fetch.go`), analyzes Wasm in `--rpc-concurrency` workers outside any transaction (`prefetch.go`) and records Wasm whose fetch failed in the fetch queue for retry. |
| Read and match | `pkg/sepmeta`, `internal/claims`, `internal/match` | `pkg/sepmeta` parses the Wasm custom sections, `internal/claims` collects what a contract says it implements, and `internal/match` checks function signatures against the rule files embedded from `rules/`. |
| SQLite index | `internal/store`, `migrations` | Schema migrations, the write transaction, the `wasm_fetch_queue` table (migration `0004`) and `Store.Backup`, which uses `VACUUM INTO` so a snapshot is safe while sync runs. |
| HTTP API | `internal/api` | The read-only `/v1` endpoints, including the `GET /v1/events/upgrades` Server-Sent Events stream of contract version changes. It uses the RPC client only for the live tip in `/v1/health`. |
| CLI | `cmd/sep47idx` | One file per command: `sync`, `serve`, `query`, `inspect`, `export` (the CSV bundle defined in `internal/store/export.go`), `backup` and the others listed in the [CLI reference](cli.md). |
| Multi-network serve | `internal/config`, `cmd/sep47idx` | `ParseNetworkMap` (`multi.go`) parses `--db mainnet=...,testnet=...`; `multiNetworkHandler` in `cmd_serve.go` opens one read-only store and one RPC client per network. |

Indexed contract data comes from the read-only SQLite connection, never from
the RPC client.

## Sync batch

![Sync batch preparation, one transaction for ledger changes and progress, and rollback on failure.](assets/architecture/sync-batch.svg)

Batch commit behavior is implemented in
[`internal/sync/loop.go`](https://github.com/Soroban-CII/soroindex/blob/main/internal/sync/loop.go).
Changes are applied in
ledger order before `last_ledger` and the ledger checkpoint are written in that
same transaction.

## CAP-85 reference fan-out

![An executable-reference change resolves the new Wasm hash and versions every contract that points to the owner and tag.](assets/architecture/exec-ref-fanout.svg)

Reference updates are applied in
[`internal/ingest/apply.go`](https://github.com/Soroban-CII/soroindex/blob/main/internal/ingest/apply.go):
the index stores the new owner/tag mapping, resolves the Wasm and updates
contracts currently referencing that pair. Contracts with other references are
not part of that fan-out.

## Failed Wasm fetches

When the node cannot return a Wasm after the RPC client's retries, ingest does
not fail the batch. `QueueWasmFetch` in `internal/store/write.go` records the
hash with its attempt count, last error and next retry time in
`wasm_fetch_queue`, and the sync loop retries it later. The number of queued
fetches is reported by `stats` (`internal/store/statistics.go`).

## Upgrade stream

`GET /v1/events/upgrades` in `internal/api/server.go` (`upgradesSSE`) sends
each contract version change as a Server-Sent Event with `id=<ledger>`, so a
client resumes from the last id it saw. The changes are read from the index by
`VersionChanges` in `internal/store/catalog.go`; the stream does not call RPC.

## Design decisions

The reasons behind the core trust, parsing, matching, storage and execution
choices are recorded in [decision records](decisions/index.md).
