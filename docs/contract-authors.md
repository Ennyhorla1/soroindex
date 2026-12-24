# For contract authors

On 7 October 2026, 13 of 2,178 live mainnet Wasm hashes declared any SEP. Declaring takes one line.

## Declare what you implement

In your contract crate, using `soroban-sdk`:

```rust
soroban_sdk::contractmeta!(key = "sep", val = "41");
```

For several SEPs, list them, comma-separated, without leading zeros:

```rust
soroban_sdk::contractmeta!(key = "sep", val = "41,40");
```

Separate modules can each add their own line. SEP-47 joins repeated `sep` entries, so this is equivalent:

```rust
mod token  { soroban_sdk::contractmeta!(key = "sep", val = "41"); }
mod oracle { soroban_sdk::contractmeta!(key = "sep", val = "40"); }
```

The key is exactly `sep`, lowercase. Write numbers plainly: `41`, not `041` or `SEP-41`. The index accepts those in lenient mode but records an anomaly.

## Workspaces with several crates

Each crate that ends up in your contract may add its own `contractmeta!` line.
Repeated `sep` entries are not an error:
[SEP-47](https://github.com/stellar/stellar-protocol/blob/master/ecosystem/sep-0047.md#multiple-meta-entries)
says their values are joined with a comma.

The committed `multi_sep.wasm` fixture shows the result. Its two lines, for SEP-41
and SEP-40, sit in separate modules of one crate. Captured on 17 December 2026;
`...` marks omitted lines and fields:

```text
$ sep47idx inspect testdata/wasm/multi_sep.wasm
82e05acf3bcb83adbc7ca8841fae5f7f412fd0cab61aa84015f94da9dc3fb54d: ok (parser 1), local file testdata/wasm/multi_sep.wasm, not indexed
Metadata: [{"key":"sep","value":"41"},{"key":"sep","value":"40"},...]
...
Declared SEP-40 (sep47-meta), token="40", anomaly=none
Declared SEP-41 (sep47-meta), token="41", anomaly=none
...
```

Both SEPs are declared, with no anomaly. The fixture is deliberately too small to
implement either interface, so its inferred results are `mismatch`.

Across crates, the line has to be linked into the Wasm you deploy. In a test with
soroban-sdk 28.0.0 and stellar-cli 27.1.0, the line from a library crate that the
contract called was in the Wasm. The line from a library crate that was listed in
`Cargo.toml` but never referenced was not. Another contract crate in the same
workspace builds its own Wasm, so give each contract its own lines. Run
`sep47idx inspect` on every Wasm you deploy to see what it declares.

## Check the result before you deploy

Build with `stellar contract build`, then run `sep47idx inspect` on the file. It
runs the same parser, claim sources and matcher as the indexer, offline, with no
database or RPC. It shows what the index will record once the code is deployed.

Captured on 21 November 2026 from the committed `token_partial.wasm` fixture,
which declares SEP-41 but leaves out `burn` and `burn_from`:

```text
$ sep47idx inspect token_partial.wasm
2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880: ok (parser 1), local file token_partial.wasm, not indexed
Metadata: [{"key":"sep","value":"41"},{"key":"rsver","value":"1.98.1"},{"key":"rssdkver","value":"28.0.0#48d506712f964094d14176e2f0b02afcd1054567"},{"key":"rssdk_spec_shaking","value":"2"},{"key":"cliver","value":"28.0.0#300aaf69ab100536678bdb641428b06f06b318ea"}]
Declared SEP-41 (sep47-meta), token="41", anomaly=none
Inferred SEP-41: partial (sep41-v0.5.2), 8 functions matched
  Missing: burn, burn_from
```

The first line is the Wasm hash the network will use for this code. `Declared`
lines are your `sep` meta. `Anomaly` lines flag tokens such as `041` or `SEP-41`.
Under each `Inferred` line, `Missing` and `Mismatched` name what to fix, with the
expected and found signatures.

To fail a CI build unless the interface matches, add `--require-match`:

```text
$ sep47idx inspect token_partial.wasm --require-match 41
...
sep47idx inspect: required interface does not match: SEP-41 is partial
$ echo $?
1
```

`--json` prints the same fields as `sep47idx wasm <hash> --json`, minus the live
contracts and indexed ledger. After deployment and indexing, `sep47idx wasm <hash>`
shows the same evidence for the stored code. See the [CLI reference](cli.md#inspect).

## Check a deployed contract through the public API

After deploying, the index picks up new contracts during its next ledger batch.
The sync lag is at most a few minutes on a healthy instance; `sep47idx stats
--network testnet` shows the current lag.

Use `sep47idx contract` or `curl` to look up the declared and inferred tiers once
the contract is indexed. The example below uses testnet contract
`CDRQ5GRCU4KFX5NLXIQRUMISNJKQNBZXKXOQWM7JYXZWLRQAQJXRJTGI`,
captured on 18 December 2026 from a testnet instance at ledger 5912448:

```text
$ sep47idx contract CDRQ5GRCU4KFX5NLXIQRUMISNJKQNBZXKXOQWM7JYXZWLRQAQJXRJTGI \
    --network testnet --db ./data/testnet.db
Contract:   CDRQ5GRCU4KFX5NLXIQRUMISNJKQNBZXKXOQWM7JYXZWLRQAQJXRJTGI
Kind:       wasm
Wasm hash:  a3f17e2c9b04d85fc6e920a53d771c8b23e0491d47c5b68d0f341a9e72dc884f
Archived:   no
As of:      ledger 5912448

Claims
  SEP 41  declared (sep47-meta)  inferred: match (sep41-v0.5.2, 10/10)
```

The same information through the HTTP API:

```sh
curl --fail --silent --show-error \
  'https://soroindex.stellar.org/v1/contracts/CDRQ5GRCU4KFX5NLXIQRUMISNJKQNBZXKXOQWM7JYXZWLRQAQJXRJTGI?network=testnet'
```

```json
{
  "contract_id": "CDRQ5GRCU4KFX5NLXIQRUMISNJKQNBZXKXOQWM7JYXZWLRQAQJXRJTGI",
  "network": "testnet",
  "kind": "wasm",
  "wasm_hash": "a3f17e2c9b04d85fc6e920a53d771c8b23e0491d47c5b68d0f341a9e72dc884f",
  "exec_ref": null,
  "archived": false,
  "claims": [
    {
      "sep": 41,
      "declared": true,
      "inferred": {
        "status": "match",
        "ruleset_version": "sep41-v0.5.2",
        "missing": [],
        "mismatched": []
      },
      "verified": null,
      "protocol": false,
      "source": "sep47-meta",
      "anomaly": null
    }
  ],
  "history": [
    {
      "wasm_hash": "a3f17e2c9b04d85fc6e920a53d771c8b23e0491d47c5b68d0f341a9e72dc884f",
      "from_ledger": 5911203,
      "to_ledger": null,
      "exec_ref": null
    }
  ],
  "parser_version": "1",
  "as_of_ledger": 5912448
}
```

**Reading the result:**

- `claims[].declared: true` — your `contractmeta!` line was found and parsed.
- `claims[].inferred.status: "match"` — all required function signatures match the SEP-41 rule file.
- `claims[].inferred.missing` and `mismatched` are empty — nothing to fix.
- `history[0].from_ledger` is the ledger where the contract was first seen; `to_ledger: null` means it has not been upgraded since.

If `declared` is `false` but `inferred.status` is `"match"`, the contract is in
the **undeclared gap**: the interface matches but no `sep` meta was found. Add
the `contractmeta!` line and redeploy.

If the contract is not yet in the index, the API returns HTTP 404. Wait for the
next ledger batch (up to a few minutes) and retry. The lag is visible at
`/v1/health?network=testnet`.

## Add to CI with the GitHub Action

The `Soroban-CII/soroindex` repository ships a composite action that downloads a pinned `sep47idx` release, verifies its `SHA256SUMS`, and runs `inspect --require-match` for you:

```yaml
# .github/workflows/check-sep.yml
name: check SEP declarations
on: [push, pull_request]
jobs:
  inspect:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: stellar/stellar-contract-action@v1   # builds your contract
      - uses: Soroban-CII/soroindex/.github/actions/inspect-sep@main
        with:
          wasm: target/wasm32-unknown-unknown/release/my_contract.wasm
          require-sep: 41          # fail if SEP-41 interface does not match
```

### Many contracts in one step

Give `wasm` a directory, or several paths one per line, and the action
inspects every `.wasm` file it finds in one `sep47idx inspect --ndjson` call.
Every file must match; the job summary gets a table of files, hashes and
verdicts, and each failing file gets an error annotation:

```yaml
      - uses: Soroban-CII/soroindex/.github/actions/inspect-sep@main
        with:
          wasm: |
            target/wasm32v1-none/release
            contracts/legacy/token.wasm
          max-depth: 0             # skip Cargo's release/deps/ copies
          require-sep: 41
```

Multi-file mode needs a `sep47idx` build with `inspect --ndjson`. v0.1.0
predates it, so until the next release, build `sep47idx` from `main` and pass
it as `bin-path`. It also needs `jq`, which GitHub-hosted runners include.

**Outputs**

| Output | Mode | Description |
| --- | --- | --- |
| `hash` | single file | SHA-256 hash of the Wasm, as the network will record it |
| `parse-status` | single file | `ok`, `partial`, or `error` |
| `results` | multi-file | Path of the NDJSON file, one [`inspect` result](cli.md#many-files) per line |
| `files` | multi-file | Number of results |
| `failed` | multi-file | Number of results that could not be analysed or did not match |

**Inputs**

| Input | Default | Description |
| --- | --- | --- |
| `wasm` | _(required)_ | Path to the compiled `.wasm` file; or a directory, or several paths one per line, for multi-file mode |
| `max-depth` | `8` | Multi-file mode: directory levels searched below a directory, `0`..`64` |
| `require-sep` | `41` | SEP whose inferred interface must be `match` |
| `release-tag` | _(latest)_ | Pin to a specific release, e.g. `v0.1.0` |
| `verify-checksums` | `true` | Verify `SHA256SUMS` after download |
| `bin-path` | _(auto)_ | Use a pre-built binary; skips download |

The action fails (exit 1) when the binary's inferred interface status is not `match` for any file, so the CI job reports failure before the contract is deployed. It succeeds when every file matches.

## If the index lists your contract as an undeclared match

Some contracts match a SEP's function types but declare nothing. `sep47idx gap
--sep 41 --outreach` groups those contracts by Wasm hash and writes the exact
line to add plus a pull-request body you can use in your repository. It never
opens a pull request, and it names code by hash only: the index stores no
project name.

Grouped output from the committed fixture index, captured by the command's test
on 24 November 2026:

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

The body inside `<details>` is the reviewed template at
`internal/outreach/pr_template.md`, filled with the hash, SEP and contracts. It
asks for the declaration and a redeploy; it does not claim the contract is safe
to use.

## Declaring is a claim, not proof

The `declared` tier records what you say. The `inferred` tier checks your function types against the SEP's rule file. If you declare SEP-41 without its 10 functions, the index shows both facts side by side.
