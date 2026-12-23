# Trust tiers

Each fact the index records belongs to exactly one tier. Tiers are never mixed.

| Tier | Meaning | Source | Networks |
| --- | --- | --- | --- |
| `declared` | The contract's meta lists the SEP | SEP-47 `sep` meta entries | all |
| `inferred` | Its spec section matches the SEP's rule file | `contractspecv0` + [rule file](rule-files.md) | all |
| `verified` | It declares the SEP **and** soroban-guard exited 0 on this exact Wasm hash | soroban-guard run | testnet only |
| `protocol` | A Stellar Asset Contract; implements SEP-41 by protocol definition | contract kind | all |

Rules:

- A Stellar Asset Contract is never `declared`. An inferred match is never presented as a claim.
- Verification belongs to a Wasm hash. After an upgrade, earlier verifications are stale and not counted.
- The **undeclared gap** is a Wasm whose inferred status is `match` and that declares nothing at all. It is always labelled inferred.
- The `verified` tier is **deferred**: with under 1% of mainnet Wasm declaring anything (7 October 2026), there is little to verify yet.

None of the tiers is a security audit. A `verified` pass means soroban-guard's checks passed on one Wasm hash.

## Worked examples

These come from the golden fixtures in `testdata/wasm`, built from the Rust sources in `testdata/contracts`. Every row is asserted by a test.

| Fixture | Declared | Inferred (SEP-41) | Why |
| --- | --- | --- | --- |
| `token_full_sep.wasm` | SEP-41 | `match` 10/10 | All 10 functions, `transfer.to: MuxedAddress` |
| `token_full_legacy.wasm` | none | `match` 10/10 | Same interface with the older `transfer.to: Address`; this is the undeclared gap |
| `token_partial.wasm` | SEP-41 | `partial` 8/10 | Missing `burn` and `burn_from` |
| `not_token.wasm` | SEP-41 | `mismatch` 0/10 | A false claim: three unrelated functions |
| `multi_sep.wasm` | SEP-41, SEP-40 | `mismatch` 1/10 | Two `contractmeta!` lines in separate modules; SEP-47 joins them |
| `no_meta.wasm` | none | `mismatch` 0/10 | Meta section stripped; spec intact |

## Spec versus exports

The spec section is metadata written at build time. Nothing in it proves the module provides the functions it lists. `Analyze` therefore also reads the module's export section (names, kinds and indices only; no function body is decoded) and compares:

- **Spec function with no export.** The spec advertises something the module does not export. The inferred tier does not count it, so the SEP-41 matcher reports it as `missing`.
- **Export with no spec entry.** The module exports a function the spec never mentions. It is recorded and does not affect the match. The Soroban SDK's placeholder export `_` is ignored.

`ReadExports` applies the limits that already guard custom sections (module size, section count, section size) and is covered by `FuzzReadExports`. If the export section cannot be read, the spec is used as written and the parse is recorded as `partial`, because nothing then shows the spec to be wrong. The two lists are available on the analysis result (`SpecNotExported`, `ExportedNotInSpec`); they are not stored in the database, which would be a schema change.
