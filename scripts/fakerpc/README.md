# fakerpc

A scriptable Stellar RPC node for offline tests and for reproducing `sync`
failures by hand. It serves `getNetwork`, `getLatestLedger` and `getLedgers`
over HTTP for a synthetic range of ledgers. A scenario file scripts failures
by method and call count.

```sh
go run ./scripts/fakerpc -addr 127.0.0.1:18545 -scenario scripts/fakerpc/scenarios/rate-limited.json
sep47idx sync --network testnet --db /tmp/rate-limited.db --rpc-url http://127.0.0.1:18545 --start-ledger 1
```

Without `-scenario` it serves testnet ledgers 1..10 with no faults, which is
what the integration workflow's compose-offline job uses.

`TestSyncScenarios` in `cmd/sep47idx` runs `sync` against every file in
[`scenarios/`](scenarios) and asserts the `expect` block, so each scenario
is a tested, reproducible example. The handler lives in `internal/fakerpc`.

## Scenarios

| File | Reproduces | sync exits |
| --- | --- | --- |
| [`rate-limited.json`](scenarios/rate-limited.json) | 429 with `Retry-After: 1`, twice | 0, after waiting 1s per retry |
| [`server-errors.json`](scenarios/server-errors.json) | a burst of 503, 503, 502 | 0, after three retries |
| [`server-errors-exhausted.json`](scenarios/server-errors-exhausted.json) | 503 on every call | 1, `rpc_unavailable`, no database created |
| [`timeouts.json`](scenarios/timeouts.json) | responses slower than `--rpc-timeout` | 0, after two timed-out attempts |
| [`retention-moved.json`](scenarios/retention-moved.json) | the node prunes history after the first batch | 1, `retention_gap`, the first batch kept |
| [`protocol-upgrade.json`](scenarios/protocol-upgrade.json) | protocol 22 to 23 at ledger 6 | 0, `last_protocol` 23 |
| [`protocol-undecodable.json`](scenarios/protocol-undecodable.json) | an upgrade whose metadata the pinned SDK cannot decode | 1, the batch with the upgrade not written |
| [`wrong-passphrase.json`](scenarios/wrong-passphrase.json) | an RPC for mainnet when sync is configured for testnet | 1, `network_mismatch`, no database created |
| [`rpc-error.json`](scenarios/rpc-error.json) | a JSON-RPC error object, which is not retried | 1, no ledger written |

## Format

A scenario is one JSON object. Unknown fields are rejected, so a misspelled
fault fails to load instead of silently never firing.

| Field | Type | Default | Meaning |
| --- | --- | --- | --- |
| `description` | string | | What the scenario reproduces. Printed when the fake starts. |
| `network_passphrase` | string | testnet | What `getNetwork` reports. |
| `oldest_ledger` | integer | 1 | Oldest retained ledger. |
| `latest_ledger` | integer | 10 | Latest ledger. Must be at least `oldest_ledger`. |
| `protocol` | integer | 0 | `ledgerVersion` in each ledger header until the first upgrade. 0 leaves it unset, and sync then records no protocol. |
| `upgrades` | array of `{ledger, protocol}` | | Protocol from a ledger onward, in ascending ledger order. |
| `undecodable_from` | integer | | From this ledger on, metadata is a `LedgerCloseMeta` arm no SDK knows, while `headerXdr` still names the protocol. |
| `activity` | object | | Contract changes in the ledgers, below. Without it every ledger is empty. |
| `faults` | array of faults | | Scripted failures, below. |
| `sync_args` | array of strings | | Flags to run sync with, after `--network testnet --db <file> --rpc-url <fake>`. The fake prints the command line. |
| `expect` | object | | The outcome `TestSyncScenarios` asserts, below. The fake ignores it. |

### Activity

`activity` makes ledgers carry contract changes, so sync writes contracts,
version rows, Wasm analyses and executable references, not only
`last_ledger`. The schedule is a function of the ledger number, so every run
against a scenario sees the same chain. `TestSyncSurvivesSIGKILL` uses it.

| Field | Meaning |
| --- | --- |
| `every` | One round of changes in every `every`-th ledger. |
| `contracts` | How many contracts the rounds cycle through. Round `k` touches contract `(k-1) mod contracts`; its first round creates it and later rounds update it. |
| `wasm` | Wasm modules, base64. Round 1 uploads all of them. |

Contract `c` with `c mod 4 = 3` is a Stellar Asset Contract. With
`c mod 4 = 2` it runs the executable reference that contract 0 owns (tag
`fake`), which each round touching contract 0 repoints, upgrading every
referencing contract. Any other contract runs `wasm[(c + generation) mod
len(wasm)]`, so with two or more modules each generation upgrades it. The
changes are in the ledger's upgrade metadata, which ingest reads like
transaction metadata.

### Faults

Each request increments a counter for its method, retries included. The
first fault whose `method` and `calls` match a request applies to it.

| Field | Meaning |
| --- | --- |
| `method` | `getNetwork`, `getLatestLedger` or `getLedgers`. |
| `calls` | `"3"` (the third call), `"2-4"` (second to fourth) or `"5-"` (fifth onward). |
| `delay` | Hold the response back for a Go duration, such as `"5s"`. Longer than `--rpc-timeout`, this is a timeout. The wait ends when the client gives up. |
| `status` | Answer with this HTTP status (300..599) instead of a result. |
| `retry_after` | `Retry-After` header, in seconds, sent with `status`. |
| `rpc_error` | Answer HTTP 200 with this JSON-RPC error object, `{"code": -32603, "message": "..."}`. Cannot be combined with `status`. |
| `oldest_ledger` | `getLedgers` only: the oldest retained ledger for these calls, as if the node pruned history. A `startLedger` below it gets the error stellar-rpc returns. |

A fault must change something: at least one of `delay`, `status`,
`rpc_error` or `oldest_ledger`.

### Expect

| Field | Meaning |
| --- | --- |
| `exit` | Exit status of `sync`. |
| `error_code` | `code` of the `--json` error (see the [CLI error catalog](../../docs/errors.md)). |
| `error_contains` | A fragment of that error's message. |
| `no_database` | sync must stop before creating the database file. |
| `last_ledger`, `last_protocol` | The stored `sync_state` values. `null` means the key must be unset, which shows a failed run wrote nothing. |
| `min_calls` | The least number of calls each method must receive. This proves a failure was retried. |
| `log_contains` | Fragments the JSON log on stderr must contain. |
