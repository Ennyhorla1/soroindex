# CLI reference

The binary is `sep47idx`. Historical outputs below were captured on 7 October 2026. Command captures were refreshed from a Linux build on 9 October 2026 (Go 1.27.2). The `maintenance` captures come from a darwin/arm64 build on 20 November 2026 (Go 1.27.4). The `inspect` captures come from a darwin/arm64 build on 21 November 2026 (Go 1.27.4). The `doctor` and `export` captures come from a linux/amd64 build on 24 November 2026 (Go 1.27.3). The `diff` captures come from a linux/amd64 build on 25 November 2026 (Go 1.27.4). The help output was captured from a linux/amd64 build on 29 November 2026 (Go 1.27.4).

Every flag also has an environment variable: `SEP47IDX_` plus the flag name in capitals, dashes as underscores (`--rpc-url` is `SEP47IDX_RPC_URL`). A flag on the command line overrides the variable. Exit codes: `0` ok, `1` error, `2` not found.

```text
$ ./sep47idx help
usage: sep47idx <command> [flags]

commands:
  backup       create a consistent online snapshot of the database (safe while sync runs)
  check        compare a seeded sample of stored contracts with live RPC entries
  contract     show a contract's claims and optional full history
  diff         compare two stored Wasm: metadata, declarations, functions and inferred verdicts
  doctor       check the database, RPC, lag, disk and rules, and suggest fixes
  export       write a checksummed CSV bundle of the index and a manifest
  gap          list contracts that match a SEP's interface but declare nothing (inferred)
  health       check HTTP health of a running sep47idx instance
  inspect      analyze a local Wasm file offline, as the indexer would
  maintenance  check integrity, refresh query statistics and vacuum while no sync is writing
  migrate      show migration status or preview pending migrations without applying them
  phase0       measure SEP-47 adoption and write the adoption report
  query        query current contracts by SEP and trust tier
  seed         validate a seed CSV against the RPC without writing to the database
  serve        serve the index through the read-only JSON API
  stats        show stored adoption gap anomalies and sync progress
  sync         seed the index, sync ledgers or recompute matches
  version      print the binary version
  wasm         show parsed Wasm metadata and interface evidence
```

## Common flags

| Flag | Default | Meaning |
| --- | --- | --- |
| `--network` | `testnet` | `mainnet` or `testnet`. The RPC's passphrase must match it. |
| `--rpc-url` | testnet: `https://soroban-testnet.stellar.org`; mainnet: none | Stellar RPC endpoint. Mainnet has no default: SDF runs no public mainnet RPC. |
| `--db` | `./data/<network>.db` | SQLite database. One file per network. |
| `--json` | off | JSON output. |
| `--rpc-timeout` | `30s` | Timeout per RPC attempt. |
| `--rpc-concurrency` | `4` | RPC requests in flight. |

## Parser and XDR limits

`sync`, `phase0`, `inspect` and `check` are the commands that parse untrusted
Wasm or XDR, so they accept the five limits that bound it. Sizes take a plain
byte count or a suffix (`4MiB`, `512KiB`, `2MB`). Each has an environment
variable, and a flag overrides it. A zero, a negative number, an unparseable
size, or anything above a hard cap is refused at startup, before a database is
opened or a byte is read.

| Flag | Env var | Default | Hard cap |
| --- | --- | --- | --- |
| `--max-wasm-bytes` | `SEP47IDX_MAX_WASM_BYTES` | `1MiB` | `64MiB` |
| `--max-section-bytes` | `SEP47IDX_MAX_SECTION_BYTES` | `256KiB` | `--max-wasm-bytes` |
| `--max-sections` | `SEP47IDX_MAX_SECTIONS` | `10000` | `--max-wasm-bytes`/2 |
| `--max-xdr-depth` | `SEP47IDX_MAX_XDR_DEPTH` | `500` | `1500` |
| `--max-xdr-base64-bytes` | `SEP47IDX_MAX_XDR_BASE64_BYTES` | `64MiB` | `256MiB` |

Raising `--max-wasm-bytes` raises the base64 cap on the `CONTRACT_CODE` entry
with it, so one flag is enough to index a larger module. The limits a `sync`
ran with are recorded in `sync_state` and printed by `stats`. Each cap and the
memory trade-off are explained in
[Self-hosting](self-hosting.md#parser-and-xdr-limits).

```text
$ sep47idx sync --db testnet.db --max-wasm-bytes 65MiB --start-ledger 1
sep47idx sync: --max-wasm-bytes: invalid limit: MaxWasmBytes is 68157440, want at most 67108864 bytes, the hard cap
$ echo "exit=$?"
exit=1
```

## Errors and exit codes

Every failure has a stable code. In text mode a command prints
`sep47idx <command>: <message>`; with `--json` (or `SEP47IDX_JSON=true`) it
writes one JSON line to stderr instead, in the same shape the API uses:

```text
$ sep47idx gap --sep 0 --json
{"error":{"code":"bad_request","message":"unexpected argument, invalid SEP or limit (want 1..500)"}}
$ echo $?
1
$ sep47idx gap --sep 49 --json
{"error":{"code":"not_found","message":"no rule file for SEP-49, so no interface can be inferred"}}
$ echo $?
2
```

Exit status is 0 on success, 1 on error and 2 when the requested object does
not exist. The full list of codes, the sentinel each maps from, and the exit
status is the [CLI error catalog](errors.md). It is generated from
`internal/clierr` by `scripts/gen-error-catalog.sh`, and a test fails when the
committed page is stale.

## phase0

Measures adoption across a network and writes `report/ADOPTION.md`, `<network>-summary.json`, `<network>-raw.csv` and `<network>-contracts.csv`.

```text
$ sep47idx phase0 --network mainnet --rpc-url https://soroban-rpc.mainnet.stellar.gateway.fm \
    --hashes report/mainnet_hashes.csv --instances report/mainnet_instances.csv --out report/
mainnet: 156173 contracts (4042 SAC, 152131 wasm, 0 wasm_ref); 2178 hashes fetched, 3083 archived; declares any SEP: 13/2178 hashes (0.60%), 16/141977 contracts (0.01%); SEP-41 match 120 hashes; undeclared gap 109 hashes
wrote report/
```

```text
$ sep47idx phase0 --network testnet --sample 2000 --out report/
testnet: 2000 contracts (112 SAC, 1842 wasm, 9 wasm_ref); 479 hashes fetched, 26 archived; declares any SEP: 0/479 hashes (0.00%), 0/1775 contracts (0.00%); SEP-41 match 17 hashes; undeclared gap 17 hashes
wrote report/
```

`--verify-db <db>` compares a summary with a database seeded from the same contracts, and exits 1 on any difference:

```text
$ sep47idx phase0 --network testnet --out report/ --verify-db s20.db
check                                    phase0      store
live SAC contracts                          112        112  ok
live wasm contracts                        1842       1842  ok
measured contracts                         1775       1775  ok
hashes run by a measured contract           479        479  ok
SEP-41 match, contracts                     100        100  ok
...
```

Other flags: `--sample`, `--strata`, `--page-size` (testnet); `--exec-refs` (mainnet, CAP-85 references); `--partial-threshold`; `--top-hashes <n>` (1..100, default 10); `--rules <dir>`; `--render-only`; `--record-instance-archival <db>`; `--record-toolchains <db>`.

`--record-toolchains` adds the `rsver`, `rssdkver` and `cliver` distribution to `ADOPTION.md` from the stored metadata of a database seeded from the same `<network>-contracts.csv`. Each version is weighted by unique hash and by contract, and a missing or ambiguous value is its own `unknown` or `multiple` bucket. With no database in the repository, the committed 7 October 2026 report records that this section was not measured rather than estimating it.

`ADOPTION.md` ranks the `--top-hashes` Wasm hashes that the most live measured contracts run, with their declared SEPs, SEP-41 interface status and share of measured contracts. One factory hash carried 125,628 of mainnet's 141,977 measured contracts (88.48%) on 7 October 2026, which is the gap between the by-hash and by-contract declaration rates. Rows name code by hash only; the index stores no off-chain project name. For a summary written before the ranking was stored, `--render-only` derives it from the committed `<network>-raw.csv`.

If testnet retention advances during sampling, the command confirms the new
bounds with a fresh successful RPC probe and retries up to three times per
failed page. It preserves the original window, strata and scan limits.
Expired planned ledger ranges are recorded in `sample.retention_gaps`, logged
as warnings, and marked as incomplete coverage in the JSON method and adoption
report. An expired stratum can therefore contribute fewer contracts than its
quota. Other RPC failures and exhausted retries still fail the command.

## sync

Seeds an index, recomputes interface matches, or applies consecutive ledger batches. With no seed or recompute option, it resumes from the database’s `last_ledger`. A new index requires a seed or `--start-ledger`.

| Flag | Meaning |
| --- | --- |
| `--start-ledger` | First ledger to index when the database has no resume point. An existing resume point takes precedence. |
| `--stop-ledger` | Stop and exit cleanly after committing this ledger sequence number. Must not be less than `--start-ledger` when both are set. `0` means no limit (default). Useful for bounded back-fills or reproducible test runs. |
| `--verify-url` | Secondary Stellar RPC URL whose `getLedgers` responses are cross-checked against the primary. The two endpoints must serve the same network passphrase. If a ledger hash in any batch does not match, the loop halts without committing that batch. |
| `--follow` | Keep polling after catching up. Combine with a seed to seed and then follow. |
| `--interval` | Positive polling duration, default `5s`. |

Each batch and its resume point commit in one transaction. A retention gap exits with an error and tells the operator to seed or backfill. Progress is JSON on stderr, including `last_ledger`, `latest_ledger`, `lag` and `caught_up`. The 30-minute testnet follow check passed on 9 October 2026 with a final lag of one ledger. The operator waived the deployed-fixture upgrade check. Offline tests exercise resume, rollback, upgrades and reference changes.

```text
$ sep47idx sync --network testnet --db s20.db --seed report/testnet-contracts.csv
seeded 2000 of 2000 contracts (0 not found, 37 archived, 0 hash hints differed); fetched 514 wasm; last_ledger 5066294
```

```text
$ sep47idx sync --network testnet --db smoke2.db --recompute
recompute: 0 recomputed, 0 no_spec, 0 need a re-fetch (analyzed before migration 0002), 0 archived before parsing
```

The seed file needs a `contract_id` column (other columns are ignored), or no header and one contract ID per line. `--allow-invocation` exists for claim sources that simulate contract calls; none ships enabled.

## gap

Lists contracts whose Wasm matches a SEP's interface and that declare nothing. The output is always labelled inferred.

Each invocation returns one bounded page: `--limit` is 1..500 (default 50),
and `--cursor` resumes after the last returned contract. The existing human
header and JSON evidence fields are retained; their count is the number of
contracts on this page. Human output writes `next cursor: ...` to stderr
when another page exists. JSON adds `next_cursor` only when there is a next
page, and retains `contracts: []` for an empty result. Pass the cursor back
with the same network and SEP; it is opaque, not a total-count or snapshot
identifier. Concurrent synchronization can change results between pages.
`SEP47IDX_LIMIT` and `SEP47IDX_CURSOR` are supported, with explicit flags
taking precedence. The read timeout covers the page query.

```sh
sep47idx gap --sep 41 --limit 100 --json
sep47idx gap --sep 41 --limit 100 --cursor '<next_cursor>' --json
```

`--outreach` returns the same gap grouped by Wasm hash instead of by contract: the contracts running each hash, the exact `contractmeta!(key = "sep", val = "41")` line to add, and the reviewed pull-request body from `internal/outreach/pr_template.md`, as Markdown or `--json`. Groups are ordered by contract count, largest first. `--limit` becomes the maximum number of hashes (1..500), and `--cursor` is rejected because the whole gap is grouped in one read. Every label says inferred: no group is a declaration and no row names a project.

```text
$ sep47idx gap --sep 41 --network testnet --db smoke.db
Undeclared gap for SEP-41 (inferred: interface matches sep41-v0.5.2, no SEP declared): 1 contracts
CDH4BTGP7GRDFO6Y24AP4RP34NMC3V2RXTTUA4ABCFRMFEYWR6AG6GK6  a5f6b06ca8fb10a7f3d12ba5fae3361f04a242054757080cf14c375b88e1c898
```

A SEP without a rule file exits 2:

```text
$ sep47idx gap --sep 49 --network testnet --db smoke.db
sep47idx gap: no rule file for SEP-49, so no interface can be inferred
```

`--outreach` output from the committed fixture index (the test fixture has two gap hashes, one with two contracts):

````text
$ sep47idx gap --sep 41 --outreach --db fixture.db
# SEP-41 outreach for undeclared interfaces

**Inferred, not declared.** Every group below matches the SEP-41 interface (sep41-v0.5.2) in the index's rule file and declares no SEP. ...

2 Wasm hashes / 3 live contracts.

## Wasm `bbbb…` — 2 contract(s)

- `CBNA…`
- `CBNQ…`

Add this line to the contract crate:

```rust
contractmeta!(key = "sep", val = "41");
```

<details>
<summary>Pull-request body</summary>
...
</details>
````

## version

```text
$ sep47idx version
sep47idx dev (go1.27.1, darwin/arm64)
```

## query

Read-only current contract queries share the API's AND/OR and tier semantics.
`--implements` is AND; `--implements-any` is OR. `--tier` defaults to declared.
`--kind`, `--limit` (1..500, default 50) and `--cursor` match the API. JSON includes
`next_cursor`; human and default one-page CSV output write continuation information to stderr.
`--csv` and `--json` cannot be combined. Environment values follow the same flag rules.

```text
$ /workspace/scratch/stage-g/sep47idx query --db /workspace/scratch/stage-g/testnet.db --implements 41 --tier inferred --limit 1 --json
{
  "contracts": [
    {
      "contract_id": "CAEWTQQW3RGKV67IK2K64BNXRFUYTPNIDKSTGZULV3E3JQMQQECTBRCR",
      "kind": "wasm",
      "wasm_hash": "7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5",
      "exec_ref": null,
      "archived": false
    }
  ],
  "next_cursor": "eyJ2IjoxLCJpZCI6IkNBRVdUUVFXM1JHS1Y2N0lLMks2NEJOWFJGVVlUUE5JREtTVEdaVUxWM0UzSlFNUVFFQ1RCUkNSIn0",
  "parser_version": "1",
  "tier": "inferred",
  "ruleset_versions": {
    "41": "sep41-v0.5.2"
  }
}
```

```text
$ /workspace/scratch/stage-g/sep47idx query --db /workspace/scratch/stage-g/testnet.db --implements 41 --tier inferred --limit 1 --csv
contract_id,kind,wasm_hash,exec_ref_owner,exec_ref_tag,archived,tier
CAEWTQQW3RGKV67IK2K64BNXRFUYTPNIDKSTGZULV3E3JQMQQECTBRCR,wasm,7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5,,,false,inferred
stderr:
next cursor: eyJ2IjoxLCJpZCI6IkNBRVdUUVFXM1JHS1Y2N0lLMks2NEJOWFJGVVlUUE5JREtTVEdaVUxWM0UzSlFNUVFFQ1RCUkNSIn0
```

### Complete CSV export

Use `query --csv --all` to stream all remaining pages, with one header and at
most `--limit` contracts loaded per page. `--all` requires `--csv`; ordinary CSV,
JSON and human queries retain their one-page behavior. An optional `--cursor`
starts the export after that cursor, using the same filters and tier.

```sh
sep47idx query --db /path/to/testnet.db --implements 41 --tier inferred --csv --all --limit 500 > contracts.csv
```

Successful complete exports do not print a continuation cursor. Output and query
errors fail the command; pages are flushed before the next query. If a later
query fails, stderr identifies the cursor before the failed page so a resumed
export can continue with `--cursor`. Each invocation writes its own header;
omit the second header when combining successful pages. A write failure may
leave a partial page, so discard that incomplete output rather than assuming
it is a complete or safely resumable export.

Each page observes the current database independently: concurrent sync may
change matches between pages. This is not a single cross-page snapshot. Use a
checkpointed frozen database when a repeatable export is required. The existing
read-command timeout (`--rpc-timeout`, default 30s) covers the entire export;
raise it for a large database. No complete result is accumulated in memory.

## contract

Accepts flags before the ID or after it. `--history` returns claims for all
versions; the ordinary detail includes version ranges and current claims.
Unresolved references and never-run verification results remain null.
A verified pass means the suite's checks passed; it is not a security audit.
Missing contracts exit 2; malformed IDs exit 1.

```text
$ /workspace/scratch/stage-g/sep47idx contract CAEWTQQW3RGKV67IK2K64BNXRFUYTPNIDKSTGZULV3E3JQMQQECTBRCR --db /workspace/scratch/stage-g/testnet.db --json
{
  "contract_id": "CAEWTQQW3RGKV67IK2K64BNXRFUYTPNIDKSTGZULV3E3JQMQQECTBRCR",
  "network": "testnet",
  "kind": "wasm",
  "wasm_hash": "7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5",
  "exec_ref": null,
  "archived": false,
  "claims": [
    {
      "sep": 41,
      "declared": false,
      "inferred": {
        "status": "match",
        "ruleset_version": "sep41-v0.5.2",
        "missing": [],
        "mismatched": []
      },
      "verified": null,
      "protocol": false,
      "source": "interface-match",
      "anomaly": null
    }
  ],
  "history": [
    {
      "wasm_hash": "7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5",
      "from_ledger": 5067557,
      "to_ledger": null,
      "exec_ref": null
    }
  ],
  "parser_version": "1",
  "as_of_ledger": 5097816
}
```

```text
$ /workspace/scratch/stage-g/sep47idx contract CAEWTQQW3RGKV67IK2K64BNXRFUYTPNIDKSTGZULV3E3JQMQQECTBRCR --db /workspace/scratch/stage-g/testnet.db --history --json
{
  "contract_id": "CAEWTQQW3RGKV67IK2K64BNXRFUYTPNIDKSTGZULV3E3JQMQQECTBRCR",
  "network": "testnet",
  "history": [
    {
      "wasm_hash": "7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5",
      "from_ledger": 5067557,
      "to_ledger": null,
      "exec_ref": null,
      "claims": [
        {
          "sep": 41,
          "declared": false,
          "inferred": {
            "status": "match",
            "ruleset_version": "sep41-v0.5.2",
            "missing": [],
            "mismatched": []
          },
          "verified": null,
          "protocol": false,
          "source": "interface-match",
          "anomaly": null
        }
      ]
    }
  ],
  "parser_version": "1",
  "as_of_ledger": 5097816,
  "next_cursor": null
}
```

## inspect

Runs the indexer's own analysis on a local Wasm file and prints the declaration,
anomalies and inferred interface verdict, with the missing and mismatched
functions. It opens no database and makes no RPC call, so it works offline,
before a contract is deployed. The file is parsed, never executed.

It calls the same code `sync` uses to analyze and store a Wasm, with the same
limits (by default 1 MiB per module, 256 KiB per section, 10,000 sections; see
[Parser and XDR limits](#parser-and-xdr-limits)). A file over the module limit
exits 1 before it is read in full, and `--max-wasm-bytes` raises that limit for
this command as it does for `sync`.
Malformed Wasm is not an error: it is analyzed and its `parse_status` and
`parse_error` are printed, as the indexer would store them.

The output reads like `sep47idx wasm` for the same code after indexing, minus
the live contracts and the indexed ledger, which a local file does not have.
`--json` prints the `wasm --json` fields that come from the code: `wasm_hash`,
`meta`, `claims`, `anomalies`, `interface_matches`, `parse_status`,
`parse_error` and `parser_version`. `TestInspectOutputMatchesIndexedWasm`
indexes every golden fixture through the ledger path and requires both outputs
to agree.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--json` | off | JSON output. |
| `--require-match` | none | Exit 1 unless the inferred status for this SEP is `match`. A SEP with no rule file is an error. |
| `--partial-threshold` | `0.5` | `match.partial_threshold`, as for `sync`. |

Exit codes: `0` analyzed, `1` error or a failed `--require-match`.

Captured on 21 November 2026 from the committed fixtures in `testdata/wasm`:

```text
$ sep47idx inspect token_partial.wasm
2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880: ok (parser 1), local file token_partial.wasm, not indexed
Metadata: [{"key":"sep","value":"41"},{"key":"rsver","value":"1.98.1"},{"key":"rssdkver","value":"28.0.0#48d506712f964094d14176e2f0b02afcd1054567"},{"key":"rssdk_spec_shaking","value":"2"},{"key":"cliver","value":"28.0.0#300aaf69ab100536678bdb641428b06f06b318ea"}]
Declared SEP-41 (sep47-meta), token="41", anomaly=none
Inferred SEP-41: partial (sep41-v0.5.2), 8 functions matched
  Missing: burn, burn_from
$ echo $?
0
$ sep47idx inspect token_partial.wasm --require-match 41
...
  Missing: burn, burn_from
sep47idx inspect: required interface does not match: SEP-41 is partial
$ echo $?
1
$ sep47idx inspect token_full_sep.wasm --require-match 41
1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96: ok (parser 1), local file token_full_sep.wasm, not indexed
Metadata: [{"key":"sep","value":"41"},{"key":"rsver","value":"1.98.1"},{"key":"rssdkver","value":"28.0.0#48d506712f964094d14176e2f0b02afcd1054567"},{"key":"rssdk_spec_shaking","value":"2"},{"key":"cliver","value":"28.0.0#300aaf69ab100536678bdb641428b06f06b318ea"}]
Declared SEP-41 (sep47-meta), token="41", anomaly=none
Inferred SEP-41: match (sep41-v0.5.2), 10 functions matched
$ echo $?
0
```

## wasm

Shows parsed metadata, declaration tokens, anomalies and interface matches.
`--limit` and `--cursor` paginate current live contracts using the code. Missing
hashes exit 2; hashes that are not 64 lowercase hex characters exit 1.

Text output lists what kept an inferred match from being complete. Under each
`Inferred SEP-N` line it prints `Missing: f, g` for absent functions and
`Mismatched f: expected (A, B) -> C, found (A) -> C` for a function with the
wrong types. A function defined twice prints `defined more than once`. For an
input that accepts several types, such as `transfer.to`, "expected" shows the
first accepted type. `--json` carries the same evidence in `missing` and
`mismatched`. `TestMatchEvidenceFromRealMatcher` checks this output against the
real matcher on the `token_partial.wasm` fixture, which prints
`Missing: burn, burn_from`. A declaration line prints `anomaly=none` or the
anomaly code.

```text
$ /workspace/scratch/stage-g/sep47idx wasm 7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5 --db /workspace/scratch/stage-g/testnet.db --json
{
  "wasm_hash": "7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5",
  "meta": [
    {
      "key": "rsver",
      "value": "1.97.1"
    },
    {
      "key": "rssdkver",
      "value": "26.1.0#175aa41306f383057a8cdfc84b68d931664fc34e"
    },
    {
      "key": "cliver",
      "value": "27.0.0#5a7c5fe76530bf4248477ac812fc757146b98cc4"
    }
  ],
  "claims": [],
  "anomalies": [],
  "interface_matches": [
    {
      "sep": 41,
      "ruleset_version": "sep41-v0.5.2",
      "status": "match",
      "ok_count": 10,
      "missing": [],
      "mismatched": [],
      "matched_variants": {
        "transfer.inputs[1]": "Address"
      }
    }
  ],
  "contracts": [
    {
      "contract_id": "CAEWTQQW3RGKV67IK2K64BNXRFUYTPNIDKSTGZULV3E3JQMQQECTBRCR",
      "kind": "wasm",
      "wasm_hash": "7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5",
      "exec_ref": null,
      "archived": false
    },
    {
      "contract_id": "CC6DOVVZ3XMBCNBWBOHELZNB2MJ5MLV4363DORZSDBQFH73CJD4VDWF2",
      "kind": "wasm",
      "wasm_hash": "7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5",
      "exec_ref": null,
      "archived": false
    },
    {
      "contract_id": "CCBMBHKOCWWHPR5WMOIFZJL3HJAIFFKHEXA4RMV5AZSTXDGR7IIAAKMF",
      "kind": "wasm",
      "wasm_hash": "7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5",
      "exec_ref": null,
      "archived": false
    },
    {
      "contract_id": "CCLDBPNWLEKX36LQ6G4M7IRXTOVTXXKIVASD34BP2ZWOJK5UM2NLEN3S",
      "kind": "wasm",
      "wasm_hash": "7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5",
      "exec_ref": null,
      "archived": false
    }
  ],
  "next_cursor": null,
  "parse_status": "ok",
  "parse_error": null,
  "parser_version": "1",
  "as_of_ledger": 5097816
}
```

## diff

Compares two stored Wasm. `contract <id> --history` says *that* a contract's
code changed; `diff` says *how*. It reads only what the index already holds: no
Wasm is fetched, parsed or executed.

```text
sep47idx diff <hashA> <hashB> [--json]
```

Both arguments must be 64 lowercase hex characters, or the command exits 1. A
hash the index has never seen exits 2 and names the hash. Flags may come before
or after the hashes.

Output has five sections, and a section with nothing to report is left out:

| Section | Compares |
| --- | --- |
| `Metadata` | every `contractmetav0` key. A key can repeat, so values are compared as a set. |
| `Declared SEPs` | declared-tier claims, by SEP and claim source, with the raw token and anomaly. |
| `Anomalies` | tokens that produced no claim, keyed by the raw token. |
| `Functions` | the stored signatures, as added (`+`), removed (`-`) and changed (`~`). |
| `Verdicts` | the inferred-tier interface match for every SEP matched on either side. |

`+`, `-` and `~` mark an addition, a removal and a change. A function's
signature already contains `->`, so a changed function reads `was ..., now ...`.
The verdict list prints every SEP, changed or not, with `~` only on the ones
that moved; nothing in it is a declaration or a verification.

The captures below come from a database built from the committed golden
fixtures, where one contract was upgraded from `token_full_sep.wasm` to
`token_partial.wasm`:

```text
$ ./sep47idx contract CAIQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAS6B --history --db fixtures.db
CAIQAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAS6B (testnet), as of ledger 140
100..140  1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96
SEP-41: declared=true, inferred=match (sep41-v0.5.2), verified=not run, protocol=false
140..current  2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880
SEP-41: declared=true, inferred=partial (sep41-v0.5.2), verified=not run, protocol=false
```

Feeding those two hashes to `diff` shows what the upgrade removed:

```text
$ ./sep47idx diff 1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96 2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880 --db fixtures.db
1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96 -> 2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880 (testnet), as of ledger 140
from 1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96: parse ok, parser 1, spec true, functions stored true
to   2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880: parse ok, parser 1, spec true, functions stored true

Functions
  - burn: (Address, i128) -> ()
  - burn_from: (Address, Address, i128) -> ()

Verdicts (inferred tier; not a claim and not a verification)
  ~ SEP-41: match (sep41-v0.5.2, 10 functions matched, implements sep41-v0.5.2) -> partial (sep41-v0.5.2, 8 functions matched)
```

`--json` carries the same comparison. Every list is sorted by key, so two runs
over the same database print identical bytes:

```text
$ ./sep47idx diff 1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96 2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880 --db fixtures.db --json
{
  "network": "testnet",
  "as_of_ledger": 140,
  "from": {
    "wasm_hash": "1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96",
    "parse_status": "ok",
    "parser_version": "1",
    "has_spec": true,
    "functions_stored": true,
    "needs_refetch": false
  },
  "to": {
    "wasm_hash": "2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880",
    "parse_status": "ok",
    "parser_version": "1",
    "has_spec": true,
    "functions_stored": true,
    "needs_refetch": false
  },
  "identical": false,
  "metadata": {
    "added": [],
    "removed": [],
    "changed": []
  },
  "declared": {
    "added": [],
    "removed": [],
    "changed": []
  },
  "anomalies": {
    "added": [],
    "removed": [],
    "changed": []
  },
  "functions": {
    "comparable": true,
    "added": [],
    "removed": [
      {
        "name": "burn",
        "from": [
          "(Address, i128) -\u003e ()"
        ]
      },
      {
        "name": "burn_from",
        "from": [
          "(Address, Address, i128) -\u003e ()"
        ]
      }
    ],
    "changed": []
  },
  "inferred_verdicts": [
    {
      "sep": 41,
      "changed": true,
      "from": {
        "status": "match",
        "ruleset_version": "sep41-v0.5.2",
        "ok_count": 10,
        "matched_version": "sep41-v0.5.2"
      },
      "to": {
        "status": "partial",
        "ruleset_version": "sep41-v0.5.2",
        "ok_count": 8,
        "matched_version": null
      }
    }
  ]
}
```

A hash the index does not hold exits 2:

```text
$ ./sep47idx diff 1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96 0000000000000000000000000000000000000000000000000000000000000000 --db fixtures.db
sep47idx diff: 0000000000000000000000000000000000000000000000000000000000000000: not found
exit=2
```

The interface comparison uses `wasm.functions_json`, added by migration 0002. A
Wasm that has a spec section but no stored signatures is reported as needing a
re-fetch rather than as having lost every function, and `identical` stays false
because the comparison could not be made. The capture below is the same pair
against a copy of the database with that one column set to NULL:

```text
$ ./sep47idx diff 1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96 2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880 --db fixtures-pre0002.db
1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96 -> 2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880 (testnet), as of ledger 140
from 1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96: parse ok, parser 1, spec true, functions stored true
to   2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880: parse ok, parser 1, spec true, functions stored false

Functions
  not compared: 2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880: no stored function signatures, so the interface cannot be compared; the Wasm needs a re-fetch (analyzed before migration 0002)

Verdicts (inferred tier; not a claim and not a verification)
  ~ SEP-41: match (sep41-v0.5.2, 10 functions matched, implements sep41-v0.5.2) -> partial (sep41-v0.5.2, 8 functions matched)
```

## stats

Reads adoption, the inferred undeclared gap, anomaly tokens and the last indexed
ledger from one database snapshot. By default it makes no network request, and
a stored sync point does not imply freshness.

`--lag` adds a fresh sync check. It asks the configured RPC (`--rpc-url` or
`SEP47IDX_RPC_URL`; testnet has a default) for its network and latest ledger.
It refuses a provider on another network. It reports `latest_ledger` and
`lag` (latest minus last indexed) in JSON, and a final
`Sync: RPC latest ledger N, lag L ledgers` line in text. A provider behind the
index is an error, not a negative lag. Without `--lag`, the JSON has no `lag`
field, so a missing value is never mistaken for lag 0.
`TestStatsCLILag` in `cmd/sep47idx/cmd_stats_test.go` covers each case.

A `Limits (recorded by the last sync)` line reports the parser and XDR limits
the last `sync` ran with, read from `sync_state`, with the same values under a
`limits` key in JSON. An index synced before those limits were recorded prints
`Limits: not recorded` rather than the binary's current defaults, because
nothing in that database says what its data was parsed with. The HTTP
`GET /v1/stats` body is a fixed surface and does not carry them.

```text
$ /workspace/scratch/stage-g/sep47idx stats --db /workspace/scratch/stage-g/testnet.db
testnet: last indexed ledger 5097816; 200 stored contracts, 9 archived
Live: 185 Wasm, 0 Wasm references (0 unresolved), 6 SAC (protocol)
Declared: 0/183 measured contracts, 0/107 used hashes
Undeclared SEP-41 gap (inferred, sep41-v0.5.2): 27 contracts, 7 hashes
Anomalies: map[]
```

```text
$ /workspace/scratch/stage-g/sep47idx stats --db /workspace/scratch/stage-g/testnet.db --json
{
  "network": "testnet",
  "adoption": {
    "LiveSAC": 6,
    "LiveWasm": 185,
    "LiveWasmRef": 0,
    "WasmRefUnresolved": 0,
    "MeasuredContracts": 183,
    "UsedHashes": 107,
    "DeclaringContracts": 0,
    "DeclaringUsedHashes": 0,
    "SEP41ByContract": {
      "match": 27,
      "mismatch": 138,
      "partial": 18
    },
    "SEP41ByUsedHash": {
      "match": 7,
      "mismatch": 98,
      "partial": 2
    },
    "GapContracts": 27,
    "GapUsedHashes": 7
  },
  "anomalies": {},
  "archived_contracts": 9,
  "total_contracts": 200,
  "last_ledger": 5097816,
  "ruleset_versions": {
    "41": "sep41-v0.5.2"
  },
  "parser_version": "1"
}
```

## serve

Requires an existing index and opens it read-only. RPC network validation runs
at startup; mainnet needs `--rpc-url`. `--addr` defaults to `:8080` and
`--rate-limit` defaults to 0 (off). `--metrics` (off by default) serves
Prometheus-text request metrics at `/metrics`; see [self-hosting](self-hosting.md).
GET requests have deadlines and CORS.
`--cors-allowed-origins` takes a comma-separated allow-list of exact origins;
it defaults to `*` when unset. `SEP47IDX_CORS_ALLOWED_ORIGINS` provides the
same setting.
SIGINT and SIGTERM shut down gracefully. The server does not sync the index.

Captured local start on 9 October 2026:

```text
$ /workspace/scratch/stage-g/sep47idx serve --network testnet --db /workspace/scratch/stage-g/testnet.db --addr 127.0.0.1:8080
serving testnet read-only on 127.0.0.1:8080
```

To serve both networks from one process, pass comma-separated
`network=value` maps for `--db` and `--rpc-url`:

- `--db mainnet=./data/mainnet.db,testnet=./data/testnet.db`
- `--rpc-url mainnet=<mainnet-url>,testnet=<testnet-url>`

The maps must name the same networks, contain at least two entries, and values
must not contain commas. Each database is opened read-only and each RPC URL is
checked against its network passphrase at startup. Do not combine this form
with `--network`. API requests then require `network=mainnet|testnet`; see the
[API reference](api.md).

The [API reference](api.md) contains actual requests and responses from this
server. No public deployment is claimed.

## check

Compares a reproducible sample of stored contracts with live RPC entries. It
opens the database read-only and never writes. Use it after a sync to catch
index drift: a contract whose kind, Wasm hash, CAP-85 reference or SAC asset no
longer matches the network.

```sh
sep47idx check --network testnet --db ./data/testnet.db --sample 100 --seed 1
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `--sample` | `100` | Contracts to compare, 1..100000. |
| `--seed` | `1` | Sampling seed. The same database and seed always pick the same contracts. |
| `--json` | off | Print the full result as JSON. |

Entries whose `lastModifiedLedgerSeq` is after the index's `last_ledger` are
counted as `changed_after_index` and skipped, because the index cannot know
about a change it has not synced yet. Entries the index already records as
archived are counted, not reported. Any other missing or differing field is a
difference. Exit 0 means no differences; exit 1 means at least one difference
or an error; exit 2 means the database has no `last_ledger`.

## maintenance

Keeps a long-running index healthy without hand-written SQL. It takes the
database write lock (`BEGIN IMMEDIATE`), then runs `PRAGMA integrity_check`,
`ANALYZE` and, when the file's `auto_vacuum` mode is incremental,
`PRAGMA incremental_vacuum`, commits, and checkpoints the WAL. It reports each
step's result and duration, the size before and after, and the total time.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--enable-incremental-vacuum` | off | Switch `auto_vacuum` to `INCREMENTAL`. SQLite applies this only through one full `VACUUM`, which rewrites the file and needs free disk about the size of the database. Later runs then vacuum incrementally. |
| `--timeout` | `1h` | Give up after this long. An unfinished run rolls back. |

Rules:

- **It refuses, without waiting, if another process holds the write lock**,
  which is what a sync does while it writes a batch. Stop `sync --follow` first.
  The lock check catches a batch in flight, but not a follow process that is
  idle between batches; if maintenance runs then, that sync's next batch waits
  up to its 10 s busy timeout and fails if maintenance takes longer.
- If the integrity check finds problems, it prints them, exits 1, and changes
  nothing else: no `ANALYZE`, no vacuum. Keep the file for diagnosis and
  restore from a backup.
- It never creates or migrates a database. It refuses a missing file, another
  network, or a schema that is older or newer than the binary.
- The read-only API can keep serving during maintenance.

Exit codes: `0` when every step succeeded, `1` otherwise (lock held, integrity
problems, bad arguments).

Captured on 20 November 2026 with a local darwin/arm64 build (Go 1.27.4) against
a testnet index synced from ledger 5,829,500 to 5,830,967 a minute earlier:

```text
$ ./sep47idx stats --db testnet.db
testnet: last indexed ledger 5830967; 311 stored contracts, 0 archived
Live: 232 Wasm, 16 Wasm references (0 unresolved), 63 SAC (protocol)
Declared: 1/248 measured contracts, 1/98 used hashes
Undeclared SEP-41 gap (inferred, sep41-v0.5.2): 40 contracts, 5 hashes
Anomalies: map[]

$ ./sep47idx maintenance --db testnet.db
database: testnet.db
lock:                      write lock held (0 ms)
integrity_check:           ok (1 ms)
analyze:                   query statistics refreshed (0 ms)
commit:                    write lock released (0 ms)
incremental_vacuum:        skipped: auto_vacuum is none, so SQLite cannot vacuum incrementally (0 free page(s)); run once with --enable-incremental-vacuum, which does a full VACUUM (0 ms)
wal_checkpoint:            WAL checkpointed and truncated (0 ms)
size before:               569344 bytes (139 pages of 4096, 0 free); on disk 569344 bytes
size after:                602112 bytes (147 pages of 4096, 0 free); on disk 602112 bytes
duration:                  3 ms

$ ./sep47idx maintenance --db testnet.db --enable-incremental-vacuum
database: testnet.db
lock:                      write lock held (0 ms)
integrity_check:           ok (1 ms)
analyze:                   query statistics refreshed (0 ms)
commit:                    write lock released (0 ms)
enable_incremental_vacuum: full VACUUM done; auto_vacuum is now incremental (3 ms)
wal_checkpoint:            WAL checkpointed and truncated (0 ms)
size before:               602112 bytes (147 pages of 4096, 0 free); on disk 602112 bytes
size after:                598016 bytes (146 pages of 4096, 0 free); on disk 598016 bytes
duration:                  7 ms
```

The first run grew the file by eight pages: `ANALYZE` created the
`sqlite_stat1` statistics table. Once `auto_vacuum` is incremental, the vacuum
runs inside the locked transaction (`--json` output, trimmed):

```text
$ ./sep47idx maintenance --db testnet.db --json
{
  "database": "testnet.db",
  "integrity_ok": true,
  "integrity": [
    "ok"
  ],
  "auto_vacuum": "incremental",
  "freed_pages": 0,
  "steps": [
...
    {
      "name": "incremental_vacuum",
      "result": "freed 0 page(s)",
      "duration_ms": 0
    },
...
  ],
...
  "duration_ms": 3
}
```

With a second connection holding `BEGIN IMMEDIATE` (opened with the `sqlite3`
shell to stand in for a sync batch):

```text
$ ./sep47idx maintenance --db testnet.db; echo "exit $?"
database: testnet.db
lock:                      error: another process holds the database write lock (stop sync before running maintenance): database is locked (5) (SQLITE_BUSY) (0 ms)
size before:               598016 bytes (146 pages of 4096, 0 free); on disk 598016 bytes
size after:                unchanged (stopped before any change)
duration:                  1 ms
sep47idx maintenance: another process holds the database write lock (stop sync before running maintenance): database is locked (5) (SQLITE_BUSY)
exit 1
```

The corrupted-database path is covered by `TestMaintainReportsCorruptedCopy` in
`internal/store/maintenance_test.go`: it flips one byte of a stored hash inside
an index page, and maintenance reports `row … missing from index …`, exits with
`ErrIntegrity`, and leaves the file byte-for-byte unchanged.

## doctor

Checks the things a stuck index fails on, in one pass, and prints the fix for
each failure. It opens the database read-only and never writes: no WAL, no
schema change, no sync_state update. Exit 0 means every check passed; exit 1
means at least one check failed or the command could not run; exit 2 is not
used.

```sh
sep47idx doctor --network testnet --db ./data/testnet.db --rpc-url https://soroban-testnet.stellar.org
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `--max-lag` | `0` | Fail when the index is more than this many ledgers behind the RPC tip. `0` reports the lag without failing. |
| `--min-free-mb` | `100` | Fail when the database filesystem has less free space than this. |

Checks, in order: `rules` (embedded rule files load and validate), `database`
(file opens read-only and carries this network's passphrase), `integrity`
(`PRAGMA quick_check`), `sync_state` (`last_ledger` exists and parses), `rpc`
(reachable and serving this network), `lag`, and `disk`. A missing database
skips `sync_state` and everything after it that needs one, so the output still
shows which check to fix first.

```text
$ ./sep47idx doctor --network testnet --db testnet.db --rpc-url https://soroban-testnet.stellar.org
PASS rules      embedded rule files load and validate
PASS database   testnet.db opens read-only and records the testnet network passphrase
PASS integrity  PRAGMA quick_check reports ok
PASS sync_state last_ledger is 5899112
PASS rpc        https://soroban-testnet.stellar.org serves testnet at ledger 5899114
PASS lag        2 ledgers behind the RPC tip
PASS disk       . has 37832 MiB free

All checks passed for testnet (testnet.db).
```

A lag threshold and a missing database, in one run each:

```text
$ ./sep47idx doctor --network testnet --db testnet.db --rpc-url https://soroban-testnet.stellar.org --max-lag 1; echo "exit $?"
PASS rules      embedded rule files load and validate
PASS database   testnet.db opens read-only and records the testnet network passphrase
PASS integrity  PRAGMA quick_check reports ok
PASS sync_state last_ledger is 5899112
PASS rpc        https://soroban-testnet.stellar.org serves testnet at ledger 5899120
FAIL lag        8 ledgers behind
     fix: check that the follow process is running and advancing, not only that health is green
PASS disk       . has 37832 MiB free

Some checks failed for testnet (testnet.db). Fix them in the order shown.
exit 1
```

```text
$ ./sep47idx doctor --network testnet --db missing.db --rpc-url https://soroban-testnet.stellar.org --min-free-mb 999999999; echo "exit $?"
PASS rules      embedded rule files load and validate
FAIL database   inspect schema: unable to open database file (14)
     fix: check --db; if the file is missing, run: sep47idx sync --network <network> --seed <contracts.csv>
PASS rpc        https://soroban-testnet.stellar.org serves testnet at ledger 5899120
SKIP lag        sync_state has no last_ledger
FAIL disk       . has 37832 MiB free, below the 999999999 MiB requirement
     fix: free space, move the database to a larger volume, or lower --min-free-mb deliberately

Some checks failed for testnet (missing.db). Fix them in the order shown.
exit 1
```

`--json` prints the same checks:

Healthy index, captured on 24 November 2026 from a linux/amd64 build (Go 1.27.3):

```text
$ ./sep47idx doctor --json --network testnet --db testnet.db --rpc-url https://soroban-testnet.stellar.org
{
  "ok": true,
  "network": "testnet",
  "db": "testnet.db",
  "checks": [
    {
      "name": "rules",
      "status": "pass",
      "detail": "embedded rule files load and validate"
    },
    {
      "name": "database",
      "status": "pass",
      "detail": "testnet.db opens read-only and records the testnet network passphrase"
    },
    {
      "name": "integrity",
      "status": "pass",
      "detail": "PRAGMA quick_check reports ok"
    },
    {
      "name": "sync_state",
      "status": "pass",
      "detail": "last_ledger is 5899112"
    },
    {
      "name": "rpc",
      "status": "pass",
      "detail": "https://soroban-testnet.stellar.org serves testnet at ledger 5899114"
    },
    {
      "name": "lag",
      "status": "pass",
      "detail": "2 ledgers behind the RPC tip"
    },
    {
      "name": "disk",
      "status": "pass",
      "detail": ". has 37832 MiB free"
    }
  ]
}
```

Index with lag, same run environment, `--max-lag 1`:

```text
$ ./sep47idx doctor --json --network testnet --db testnet.db --rpc-url https://soroban-testnet.stellar.org --max-lag 1
{
  "ok": false,
  "network": "testnet",
  "db": "testnet.db",
  "checks": [
    {
      "name": "rules",
      "status": "pass",
      "detail": "embedded rule files load and validate"
    },
    {
      "name": "database",
      "status": "pass",
      "detail": "testnet.db opens read-only and records the testnet network passphrase"
    },
    {
      "name": "integrity",
      "status": "pass",
      "detail": "PRAGMA quick_check reports ok"
    },
    {
      "name": "sync_state",
      "status": "pass",
      "detail": "last_ledger is 5899112"
    },
    {
      "name": "rpc",
      "status": "pass",
      "detail": "https://soroban-testnet.stellar.org serves testnet at ledger 5899120"
    },
    {
      "name": "lag",
      "status": "fail",
      "detail": "8 ledgers behind",
      "fix": "check that the follow process is running and advancing, not only that health is green"
    },
    {
      "name": "disk",
      "status": "pass",
      "detail": ". has 37832 MiB free"
    }
  ]
}
```

**Check names explained:**

| Name | What it checks |
| --- | --- |
| `rules` | The embedded SEP rule files (e.g. `sep-0041.json`) parse without error. A failure here means the binary is corrupted; reinstall. |
| `database` | The SQLite file opens read-only and its `network_passphrase` matches `--network`. A missing file or a wrong network are distinct fix paths. |
| `integrity` | `PRAGMA quick_check(1)` runs one consistency pass. It catches page-level corruption without reading the whole file. |
| `sync_state` | `sync_state.last_ledger` exists and is a valid ledger number. A missing value means no sync has ever run. |
| `rpc` | The RPC endpoint is reachable and reports the same network passphrase. A wrong passphrase means the URL points at the wrong network. |
| `lag` | `latest_ledger − last_ledger`. With `--max-lag 0` (default) this never fails; with `--max-lag N` it fails when the gap exceeds N ledgers. |
| `disk` | The filesystem holding the database has at least `--min-free-mb` (default 100) MiB free. |

## export

Writes the whole index as CSV plus `manifest.json`, for researchers and for
anyone who wants the data without running the server. The export is one
read-only transaction: every file shows the same ledger, even if a sync is
committing while it runs. Each table is streamed row by row, so memory does
not grow with the table.

```sh
sep47idx export --network testnet --db ./data/testnet.db --out bundle/
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `--out` | none (required) | Directory for the bundle. Created if missing; existing files with the same names are overwritten. |

Six tables are written in this order: `contracts.csv`, `versions.csv`,
`wasm.csv`, `claims.csv`, `anomalies.csv`, `matches.csv`. Column order is
stable; new columns are appended, never inserted. A NULL value is an empty
field. The timestamp-free manifest makes an unchanged index re-export
byte-identically, so a checksum change always means the data changed.

`contracts.csv` columns:

| Column | Meaning |
| --- | --- |
| `contract_id` | `C...` strkey. |
| `kind` | `wasm`, `wasm_ref` or `sac`. |
| `current_wasm_hash` | Resolved hash, empty for a SAC or an unresolved reference. |
| `exec_ref_owner`, `exec_ref_tag` | CAP-85 reference, empty unless `kind` is `wasm_ref`. |
| `sac_asset` | `native` or `CODE:ISSUER`, empty for Wasm contracts. |
| `created_ledger`, `updated_ledger` | Ledger numbers, empty when unknown. |
| `archived` | `1` when the contract's entries are archived. |
| `declared_seps` | Comma-separated SEPs from the contract's meta, ordered. |
| `inferred_seps` | SEPs whose current rule file the contract's spec matches. |
| `verified_seps` | SEPs with a passing testnet verification for this exact hash. |
| `protocol_seps` | `41` for a SAC, otherwise empty. |

The four tier columns are separate on purpose (see the trust-tier rules in the
README): a contract that matches SEP-41 without declaring it is never in
`declared_seps`, and a SAC is never in `declared_seps` either.

`versions.csv` columns: `contract_id`, `wasm_hash`, `exec_ref_owner`,
`exec_ref_tag`, `from_ledger`, `to_ledger` (empty while current). The remaining
files are the stored tables verbatim: `wasm.csv` (hash, size, flags,
`meta_json`, `functions_json`, CLI interface version, parse status and version),
`claims.csv` (hash, SEP, source, raw token, anomaly), `anomalies.csv` (hash,
raw token, anomaly) and `matches.csv` (hash, SEP, ruleset version and rule-file
sha256, status, OK count, missing/mismatched/variants JSON, computed at).

```text
$ ./sep47idx export --network testnet --db testnet.db --out bundle; echo "exit $?"
Wrote 6 files to bundle for testnet at ledger 5899112
  contracts.csv         1 rows  7d5d73e08ea4d339f0c4a501578211d32fed1d3e496d40a850b9f3c03563d523
  versions.csv          1 rows  a5390cfcbb7734f1e9973530ff9e10e171f3cf722ef87463ceb205a5090948a7
  wasm.csv              0 rows  f4ac2447998ee0bd562d1214b412d925b1994908e5460a70ae57972f6a4361d5
  claims.csv            0 rows  9db7bcce8424b1ca3228078a5f7fed8416c768fcafe281a161742a02bc94c5a8
  anomalies.csv         0 rows  9ed2a3011fba347c15f08979abb8fecae24e443d14a1a89afc116169e28f89f9
  matches.csv           0 rows  d5feeca47388b93efc48cec352c5ff94ae7f1f12f3424681e34e86320f0fb9c1
exit 0
```

```text
$ cat bundle/manifest.json
{
  "format": "sep47idx-export",
  "format_version": 1,
  "network": "testnet",
  "last_ledger": 5899112,
  "schema_version": 5,
  "parser_version": "1",
  "ruleset_versions": {
    "41": "sep41-v0.5.2"
  },
  "files": [
    {
      "name": "contracts.csv",
      "rows": 1,
      "sha256": "7d5d73e08ea4d339f0c4a501578211d32fed1d3e496d40a850b9f3c03563d523"
    },
...
  ]
}
```

With one SAC contract in the database:

```text
$ cat bundle/contracts.csv
contract_id,kind,current_wasm_hash,exec_ref_owner,exec_ref_tag,sac_asset,created_ledger,updated_ledger,archived,declared_seps,inferred_seps,verified_seps,protocol_seps
CDLZFC3SYJYDZT7K67VZ75HPJVIEUVNIXF47ZG2FB2RMQQVU2HHGCYSC,sac,,,,native,,4609662,0,,,,41
```

A re-export of the unchanged index is byte-identical:

```text
$ ./sep47idx export --network testnet --db testnet.db --out bundle2 >/dev/null && cmp bundle/manifest.json bundle2/manifest.json && echo "manifest identical"
manifest identical
```

## verify

Deferred by the recorded Phase 0 adoption decision. No verifier command or
transaction submission ships in this build.
