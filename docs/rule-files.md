# Writing a rule file

A rule file lists the functions a SEP requires, by type. The matcher compares a contract's `contractspecv0` functions with it. Rule files live in `rules/` and are named `sep-NNNN.json` after their SEP.

## Format

`rules/sep-0041.json`, derived from SEP-41 v0.5.2 (updated 24 August 2026), first lines:

```json
{
  "sep": 41,
  "ruleset_version": "sep41-v0.5.2",
  "source": "stellar/stellar-protocol ecosystem/sep-0041.md, Version 0.5.2, Updated 2026-08-24; diffed against live text (commit 4db3e802b2) on 2026-10-07",
  "required": [
    {"fn": "allowance", "inputs": [["Address"],["Address"]], "output": ["i128"]},
    {"fn": "transfer",  "inputs": [["Address"],["MuxedAddress","Address"],["i128"]], "output": []}
  ],
  "optional": []
}
```

- Each element of `inputs` is one parameter: the list of types accepted at that position. `transfer.to` accepts `MuxedAddress` (added in SEP-41 v0.4.0) or the older `Address`.
- Types use canonical names: `Address`, `MuxedAddress`, `i128`, `u32`, `String`, `Option<T>`, `Vec<T>`, `Map<K,V>`, `Result<T,E>`, `(A,B)`, `BytesN<32>`, and `udt:<Name>` for user-defined types.
- Rule files can define user-defined types in an optional top-level `types` object, declaring a type once by structure (struct fields, union cases) to match functions structurally regardless of the type name used by the contract.
- Only types and their order are compared, never parameter names or struct field names.
- `ruleset_version` changes whenever the rules change. `sep47idx sync --recompute` then re-matches stored Wasm without fetching anything.

- The first type at each position is the type the SEP text names. Later types are accepted for compatibility with earlier versions of the SEP.

### Events

A rule file can also list the events its SEP specifies, in an optional `events` array. `rules/sep-0050.json` (SEP-50 v0.2.0) has six; two of them:

```json
"events": [
  {"name": "transfer", "topics": [["Address"],["Address"]], "data": [["u32","u64","u128","u256"]], "data_format": "single-value"},
  {"name": "approve",  "topics": [["Address"],["u32","u64","u128","u256"]], "data": [["Address"],["u32"]], "data_format": "map"}
]
```

- `name` is the event's prefix topic. `topics` lists the types of the topics after it, and `data` the types of the data values, in the order the SEP gives them; each position lists the accepted types, as `inputs` does.
- `data_format` is optional: `single-value`, `vec` or `map`, the layout `contractspecv0` records for the event. Set it when the SEP fixes the layout (a `#[contractevent]` struct in the SEP text is a map unless it says otherwise). An event with the right types in another layout is mismatched with reason `data_format`, because a reader that looks values up by key finds nothing in a vec. Leave it out when the SEP does not say; then only the types are compared.
- Quote each event from the SEP's Events section and say so in `source`. Event matching is reported apart from functions and does not change the function `status`.

[`rules/schema.json`](https://github.com/Soroban-CII/soroindex/blob/main/rules/schema.json) validates every rule file; CI runs it (`make rules-check`).

## Historical versions and `matched_version`

`rules/history/` keeps earlier versions of a SEP's interface, named `sep-NNNN-vX.Y.Z.json`. Only the top-level `sep-NNNN.json` produces the stored status and the inferred tier. History is used for one thing: reporting the newest version of the SEP that a Wasm's interface implements. That appears as `matched_version` on API matches and in the `wasm`, `contract` and `inspect` output. `sync` also stores it with each verdict, so `GET /v1/contracts?matched_version=` and `query --matched-version` can filter on it (see [Matched versions](api.md#matched-versions)). After adding a history file, run `sep47idx sync --recompute`, which corrects the stored versions without changing any status.

Each version is checked strictly. Only the first type at each position counts, because that is the type that version's text names. A token with `transfer.to: Address` is `match` against the current SEP-41 file, which still accepts `Address`. Its `matched_version` is `sep41-v0.3.0`, the last version before `MuxedAddress`.

| File | Version | stellar-protocol commit | Interface |
| --- | --- | --- | --- |
| `sep-0041.json` | 0.5.2 | `4db3e802b2929c865a27bd43f2544c979150137d` | 10 functions, `transfer.to: MuxedAddress` (since v0.4.0, `15335f1e6d7cdb1498741aa6038c8f04c08dc2b6`) |
| `history/sep-0041-v0.3.0.json` | 0.3.0 | `1e09d9f6363516a4d717cb8780b580c05bd59407` | 10 functions, `transfer.to: Address`; unchanged since v0.2.0 (`306bd66735abf0401ee075578f7567832578e4bb`) |
| `history/sep-0041-v0.1.0.json` | 0.1.0 | `03a1aed540a231ecaddb12c7171e820e0758e061` | 11 functions, adds `spendable_balance` |

v0.2.0 has no file of its own. Its function list is identical to v0.3.0, so v0.3.0 would always be the newest match. The commits come from `gh api "repos/stellar/stellar-protocol/commits?path=ecosystem/sep-0041.md"`, read on 23 November 2026.

On the golden fixtures, `token_full_sep.wasm` reports `sep41-v0.5.2`, `token_full_legacy.wasm` reports `sep41-v0.3.0`, and `token_partial.wasm` and `not_token.wasm` report `null` (`internal/match/versions_test.go`).

A historical file must describe a SEP that has a current file. It must name exactly one type per input position, have a `ruleset_version` equal to its file name's version, be older than the current file, and have no `requires`. The loader rejects anything else.

## SEP-44: Token Memo Extension

`rules/sep-0044.json` (`sep44-v0.2.1`) is derived from SEP-44 Version 0.2.1, updated
9 September 2024, status Draft. The SEP file last changed in stellar-protocol commit
`d4d17e6c73` (17 June 2025); I read it at master `347763fe47` on 23 December 2026. The text
defines one trait, which the rule file copies:

```rust
pub trait TokenInterface {
    fn transfer_memo(env: Env, from: Address, to: Address, amount: i128, memo: u64);
}
```

The file `requires` SEP-41, so a contract matches only when it also has every SEP-41
function. That counts toward `ok_count`: a plain SEP-41 token scores 10 of 11 and is
`partial`, with `transfer_memo` missing. The SEP's `transfer` event has a fourth topic
the SEP does not type, so no event is matched.

`internal/match/sep44_test.go` covers a SEP-41 + SEP-44 token (`match`), a SEP-41-only
token (`partial`), `transfer_memo` alone (`mismatch`) and a wrong memo type with function
lists built in Go, and runs the rule file on three golden Wasm files: `token_memo_sep44.wasm`
(`testdata/contracts/token_memo_sep44`: SEP-41 plus `transfer_memo`, declaring `sep=41,44`;
`match`), `token_full_sep.wasm` (SEP-41 only; `partial`, `transfer_memo` missing) and
`token_partial.wasm` (`partial`, `burn`, `burn_from` and `transfer_memo` missing).
`token_memo_sep44.wasm` is built by `scripts/build-fixtures.sh` like the other fixtures.

## Check a rule file before sending it

`sep47idx rules` is the offline loop for writing a file. It reads files only and
never touches a database or the network.

```text
$ sep47idx rules list
SEP-44  sep44-v0.2.1  sep-0044.json
  sha256: 1f3314a75cc368191de93a4f615579b39bfcf9738be55f58c06b8727748cdeb5
  rules:  1 required, 0 optional, 0 events, requires SEP-41
  source: stellar/stellar-protocol ecosystem/sep-0044.md, Version 0.2.1, ...
...
```

`rules list` shows every embedded rule file, or the files in `--rules DIR`, with the
SHA-256 of its bytes.

`rules check FILE` runs what the loader runs and says where the first defect is, as
`file:line:column: path: message`. It exits 1 on a problem and 0 otherwise. A warning
(for example, the same `ruleset_version` as the loaded file) does not fail it. It
checks the JSON, unknown fields, the rules in `rules/schema.json`'s sense, that a
`sep-NNNN.json` file name matches its `sep`, that every `requires` SEP is known
and that the candidate adds no `requires` cycle.

```text
$ sep47idx rules check rules/sep-0044.json
rules/sep-0044.json: warning: ruleset_version sep44-v0.2.1 is the version already loaded for SEP-44; change it if any rule changed, so sync --recompute re-matches
rules/sep-0044.json: ok (SEP-44, sep44-v0.2.1)

$ sep47idx rules check bad/sep-0044.json
bad/sep-0044.json:7:73: required[0].inputs[3]: transfer_memo: input 3 type "u64" invalid or repeated
```

`rules try FILE WASM` runs the matcher with the candidate in place of the loaded file
for its SEP, against a local Wasm, and prints the verdict as `wasm` and `inspect` do. With
`--json` it prints the same `interface_matches` object the API returns.

```text
$ sep47idx rules try rules/sep-0044.json testdata/wasm/token_full_sep.wasm
1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96: ok (parser), local file testdata/wasm/token_full_sep.wasm, tried with sep-0044.json
Inferred SEP-44: partial (sep44-v0.2.1), 10 functions matched
  Missing: transfer_memo
  Extra: mint, upgrade, __constructor
  Coverage: 10 required OK, 0 optional OK, 3 extra
  Matched variants: transfer.inputs[1]=MuxedAddress
```

(`token_full_sep.wasm` is a SEP-41 token without `transfer_memo`, so SEP-44 is `partial`.) A candidate that fails `check` is not tried.

## Status thresholds

The threshold remains configurable. The mainnet census calculation and the
decision to retain 0.5 are recorded in
[SEP-41 partial-threshold calibration](threshold-calibration.md).

| Status | Condition |
| --- | --- |
| `match` | Every required function present with accepted types |
| `partial` | At least half of the required functions OK (`--partial-threshold`, default 0.5) |
| `mismatch` | Fewer than half OK |
| `no_spec` | The Wasm has no spec section |

On mainnet (7 October 2026), 34 live Wasm hashes score 8 of 10 for SEP-41. 30 of them lack exactly `burn` and `burn_from`; they are `partial`, not `match`, because SEP-41 v0.5.2 marks no function optional.

## SEP-49: Upgradeable Contracts

SEP-49 (Upgradeable Contracts) defines contract upgradeability and administration,
not a contract interface specification. It describes how a contract can be upgraded,
including admin key management, upgrade authority, and version tracking. Because it
does not define contract functions (like `transfer`, `balance`, etc.) whose types
the matcher can check, no `rules/sep-0049.json` rule file is needed or appropriate.

The SEP-49 text reviewed was the version found on sep-49.org as of 7 October 2026;
it addresses governance and upgrade mechanisms, not interface functions. The matcher
therefore cannot (and should not) attempt to check SEP-49 by type, consistent with
the project's design of only checking SEPs that define concrete interface functions.

## PR checklist for a new rule file

- [ ] Fetched the SEP's current text and listed the commit you read.
- [ ] Every required function and type matches the text; nothing optional marked required.
- [ ] `source` names the SEP file, its version, its updated date, and the date you diffed it.
- [ ] `make rules-check` passes.
- [ ] `sep47idx rules check` prints no problem for the file, and `sep47idx rules try` gives the verdict you expect on a Wasm that should match and one that should not.
- [ ] A test in `internal/match` covers at least one matching and one mismatching spec.
