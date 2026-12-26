# How it works

## Reading a contract

A Soroban contract's Wasm carries two custom sections the index reads:

- `contractmetav0`: key/value meta entries. SEP-47 uses the key `sep`, with a comma-separated list of SEP numbers. Several `sep` entries are normal: each Rust module may add its own, and SEP-47 joins them.
- `contractspecv0`: the declared interface. It lists functions with their
  parameter and return types, and events with their names, prefix topics,
  parameter names and types, topic/data locations, and data format.

`pkg/sepmeta` reads both. It treats the bytes as hostile: every length is checked against the bytes remaining and a configured limit before anything is allocated, and malformed input is an error, never a crash. Four fuzz targets ran 10 minutes each on 7 October 2026 without a failure. On 25 November 2026 `FuzzReadCustomSections`, which now also checks `ReadCustomSectionsAt` against `ReadCustomSections`, ran 10 minutes (22,888,448 executions), and two structure-aware targets that build valid spec and meta streams ran 10 minutes each (`FuzzDecodeSpecStructured`: 9,756,093 executions; `FuzzDecodeMetaStructured`: 11,615,694). None failed. The first 30 seconds of `FuzzDecodeSpecStructured` found one misclassification, fixed before those runs; its input is committed under `pkg/sepmeta/testdata/fuzz/`. The index never executes Wasm.

Event specs describe the event layout, not event behavior. The parser reports
the declared prefix topics and the types and locations of parameters, but it
does not inspect runtime event emissions or prove that a contract emits an
event. `mint` and `clawback`, for example, are event specs in SEP-41 rather
than functions; static interface matching must treat them as events.

Tokens that do not follow SEP-47's format are kept, not dropped: `041` and `SEP-41` count as 41 in the default lenient mode, with a `leading_zero` or `prefixed_token` anomaly recorded. `abc`, empty tokens, and values over 4 KiB produce no SEP and are recorded as anomalies.

### Agreement with stellar-cli and the Python SDK

Two other tools read SEP-47 data: `stellar contract info meta` and `stellar contract info interface` in stellar-cli, and `ContractMeta.supported_seps()` in the Python stellar-sdk. stellar-cli prints meta entries and the interface but does not parse SEP numbers. `scripts/record-conformance.sh` runs stellar-cli 30.0.1 and stellar-sdk 17.0.1 (Python 3.13.18) on all 18 golden fixtures and all 25 meta vectors, and commits their output under `testdata/conformance/`. `TestConformanceWithStellarCLIAndPythonSDK` then compares `pkg/sepmeta` with those recordings. Plain `go test` needs neither tool.

All three agree on the meta entries of every input and on the function signatures of every fixture. On the 18 fixtures the SEP lists match Python's exactly. Each tool's whole-contract answer is the composition of its answers for each comma-separated part, so every whole-contract difference traces back to a part-level difference below. The differences below are intentional. The test fails if an unlisted difference appears, or if a listed one no longer occurs. Recorded on 23 December 2026 with stellar-cli 30.0.1, stellar-sdk 17.0.1, and Python 3.13.18. The stellar-cli 28.0.0 used to build the fixtures gave byte-identical recordings.

| ID | Example | Other tool | sepmeta | Why sepmeta differs |
| --- | --- | --- | --- | --- |
| `leading-zero` | `041` | Python returns 41, in strict mode too | Lenient: 41 with `leading_zero`. Strict: dropped | SEP-47 numbers have no leading zeros. Strict mode follows the text, and lenient mode records the deviation. |
| `prefixed-token` | `SEP-41`, `sep41`, `SEP-041` | Python skips the token (strict mode raises) | Lenient: 41 with `prefixed_token`. Strict: dropped | The author's intent is clear. The declared tier is informative and shows the anomaly next to the SEP (CLAUDE.md §5.2). |
| `unicode-digits` | `٤١` (Arabic-Indic digits) | Python returns 41, because `str.isdecimal()` accepts any Unicode decimal digit | Dropped as `non_numeric` | SEP-47 numbers are ASCII decimal. Reading other scripts' digits would credit a contract with a SEP it never wrote in the specified form, so sepmeta claims less. |
| `unicode-space` | `41` with a no-break space (U+00A0) before or after it, or an em space (U+2003) before it | Python returns 41, because `str.strip()` removes any Unicode whitespace | Dropped as `non_numeric` | SEP-47 says nothing about whitespace. sepmeta trims only ASCII whitespace (space, tab, CR, LF, VT, FF), as CLAUDE.md §5.2 specifies. A no-break space usually comes from copying text out of a web page or a document, so the value is not the plain list SEP-47 shows, and the index claims less. The anomaly keeps the token visible. |
| `oversized-digits` | `1234567` | Python returns 1234567 | Dropped as `oversized` | No SEP number has more than 6 digits. The cap keeps hostile meta from creating arbitrary SEP numbers. |
| `oversized-value` | a 5,000-byte value `41,41,…` | Python splits it and returns 41 | One `oversized` token, no SEP | A value over 4 KiB is not split at all, so a hostile contract cannot make the parser do unbounded work. |
| `strict-raises` | `41,,46`, `abc`, `SEP-41` | Python's strict mode raises `ValueError` for the whole contract | Strict: drops the bad token and keeps 41 and 46, with an anomaly | An index must record every contract. One bad token must not hide the valid ones, and the anomaly keeps it visible. |
| `cli-escapes` | a tab, `41`, a carriage return; `٤١` | stellar-cli JSON prints the escape text `\t41\r` and `\xd9\xa4\xd9\xa1` (a backslash, then letters) | The raw bytes | Display only. The CLI escapes control and non-ASCII bytes. The decoded values are identical. |
| `cli-absent-section` | `no_meta.wasm`, every vector's interface | stellar-cli exits with `no meta present` or `no interface present` | No entries and no error | A missing section is a normal state for a contract, not a failure. |

To regenerate the recordings after adding a fixture or vector, or after bumping a tool version in the script:

    STELLAR_CLI=/path/to/stellar-30.0.1/stellar ./scripts/record-conformance.sh
    go test ./pkg/sepmeta -run Conformance -v

## Where a contract's code comes from

A contract instance names its executable in one of three ways:

1. a Wasm hash;
2. the Stellar Asset executable (a SAC);
3. since protocol 28 (CAP-85), an **external reference** to a Wasm hash held in another contract's storage entry.

For an external reference, the index resolves the hash through the owner's entry. When that entry changes, every contract that references it is upgraded at once, though none of their own entries changed. The index tracks that.

## Verifying fetched code

When the indexer fetches contract code via `getLedgerEntries`, it verifies that the SHA-256 of the returned Wasm bytes matches the hash stored in the `ContractCode` key. This check prevents a compromised or misbehaving RPC provider from attaching another contract's metadata to a given hash.

- If the hashes match, the code is stored normally and analysis proceeds.
- If the hashes do not match, the code is stored with `parse_status='error'` and produces no claims or interface matches. The error message records the key hash versus the computed hash.

This verification happens in `internal/ingest/fetch.go` (`FetchCode`) before any parsing or storage occurs. The `Code` struct records `HashMismatch` and `HashMismatchMsg`; `EnsureWasm` stores `parse_status='error'` for mismatched entries.

## Building an index

Today an index is built by **seeding** from a list of contract IDs (`sync --seed`): the Hubble export, a Phase 0 sample, or any list. For each contract the index reads the current instance, fetches each Wasm once, and stores claims, anomalies and interface matches in SQLite. Every write is idempotent: seeding twice leaves every table byte-identical.

A seeded version row starts at the instance's last-modified ledger. Earlier history is unknown and not claimed.

Seeding overlaps its RPC round trips. A pool of `--rpc-concurrency` workers (default 4) prepares batches of 200 contracts: it reads instances, resolves references, and fetches and parses each new Wasm once. It runs at most twice the pool size ahead of the writer. Batches still commit one transaction at a time, in file order. A failed or cancelled batch stops the pool, and nothing after it is committed. `last_ledger` is written only after every batch has committed. Incremental sync uses the same pool to fetch and parse a batch's new Wasm before the batch's transaction opens.

## Archival

Stellar archives entries whose TTL passes. On 7 October 2026, 3,083 of 5,261 mainnet Wasm hashes and 74,959 of 156,173 mainnet contract instances were archived. The index marks archived code and instances. It never deletes claims because an entry was archived; it keeps the last known data.

## Incremental sync

The sync loop reads `getLedgers` in batches of up to 200 ledgers. It applies instance, code, reference and archival changes in network order. Every batch and its `last_ledger` commit in one transaction, so a failed batch can be resumed. That holds when the process is killed outright, too: `TestSyncSurvivesSIGKILL` (build tag `killresume`, run nightly) kills `sync` at random moments against `scripts/fakerpc`, restarts it, and compares the finished database with an uninterrupted run, table by table. On 20 December 2026 a run on Windows, where the kill is `TerminateProcess`, landed 50 kills across 28 rounds, and every database was equal. Reference updates upgrade the contracts that currently reference that owner and tag. Unresolved or archived references have no current claims.

Each committed batch also records, in the same transaction, the protocol version of its last ledger (`last_protocol`) and that ledger's hash (`ledger_checkpoint`). `stats` and `/v1/health` report `last_protocol`, and sync logs a `protocol change` record when it changes.

Wasm fetches that fail after RPC retries stay in a retry queue. `stats` and
`/v1/stats` report the queue size and the lowest first-failure ledger. The
ledger is `null` for an empty queue and whenever any queued entry has no
recorded originating ledger, such as an entry from before migration 0009 or
from a seed without a ledger. This avoids inferring the queue's oldest item
from wall-clock timestamps.

A seeded index resumes with `sync`; `--follow` polls after catching up. An index without a seed needs `--start-ledger`. If its next ledger is older than the RPC retention window, the loop returns an error before applying a batch. It rechecks the latest ledger before reporting `caught_up`. Behind a load-balanced RPC, `getLedgers` can reach a node a ledger or two behind the one that reported the tip and be refused with `-32600`; the loop then logs `rpc node behind the tip`, waits a second and rechecks the window, up to five times in a row, and writes nothing in between. A real retention gap is still reported as one.

### Protocol upgrades

When a protocol upgrade adds XDR that the pinned go-stellar-sdk cannot decode, sync stops with `ErrUnknownXDR`. The message names the ledger, the protocol it closed under (read from the raw header bytes), and the pinned SDK version. Here is the message that `TestUnknownXDRNamesLedgerProtocolAndSDK` produces. It takes recorded testnet ledger 5062907 and patches its `StellarValueType` to 7 (captured 23 November 2026):

```text
ledger metadata uses XDR this build cannot decode: ledger 5062907, protocol 29: upgrade github.com/stellar/go-stellar-sdk (pinned v0.8.0) to a version that supports protocol 29: decoding LedgerCloseMetaV2: decoding LedgerHeaderHistoryEntry: decoding LedgerHeader: decoding StellarValue: decoding StellarValueExt: decoding StellarValueType: '7' is not a valid StellarValueType enum value
```

Nothing from that batch is written. Upgrade the SDK (its own commit with a test run), rebuild, and run `sync` again. It resumes at the same ledger.

### Network resets

Testnet and futurenet are reset from time to time. Ledger numbers restart under the same passphrase. An index built before a reset describes contracts that no longer exist. Sync refuses to continue, with `ErrNetworkReset`, before it writes anything, when either:

- the stored `last_ledger` is more than 17,280 ledgers (about a day) ahead of the RPC's latest ledger. A node a few ledgers behind gets the ordinary "stored ledger exceeds RPC latest" error instead; or
- the RPC still retains the checkpoint ledger, but its hash differs from the stored `ledger_checkpoint`. This catches a reset even after the new network has passed the old ledger number.

What to do: keep the old file if you want its history, and start a new index in a new `--db` file, seeded or with `--start-ledger`. Do not point sync at the old file again. A seed-only index has no checkpoint until its first sync batch commits, so only the ledger-number check applies to it.

These paths have offline tests. The 30-minute testnet follow check passed on 9 October 2026 with a final lag of one ledger. The operator waived the deployed-fixture upgrade check.

See the [Stage F validation evidence](archive/stage-f-progress.md) for the completed offline and live-follow checks and the explicit fixture waiver.
