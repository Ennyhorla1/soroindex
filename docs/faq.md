# Frequently asked questions

## Why do the declared and inferred counts differ?

They measure different things. The **declared** count is based on `sep` entries
in a contract's metadata — what the contract says it does. The **inferred** count
is based on matching the contract's exported function signatures against a rule
file — what the code's interface actually looks like. A contract can declare a
SEP without matching the interface (`declared` but not `inferred`), or match the
interface without declaring the SEP (the [undeclared gap](#what-is-the-undeclared-gap)).
See [Trust tiers](trust-tiers.md) for the full definitions.

## Why are SACs listed as "protocol" rather than "declared"?

Stellar Asset Contracts implement SEP-41 by definition — the protocol guarantees
it. Recording them as `declared` would mix a protocol guarantee with a
self-reported claim, which the index never does. Tiers are never mixed. See
[Trust tiers — Tier definitions](trust-tiers.md).

## What does "archived" mean?

A contract or Wasm entry becomes **archived** when the Stellar network moves its
ledger entry out of the live state (the entry's `liveUntilLedgerSeq` has passed).
The index keeps the last-known data — claims, interface match, version history —
but marks the entry archived and excludes it from live counts. The contract is no
longer callable on-chain in its current state. Redeploying or bumping the TTL
brings it back into the live set. See
[How it works — Archival](how-it-works.md).

## Why does a contract show no claims?

Three common reasons:

1. **The contract has no `sep` meta and no spec section.** It neither declared
   anything nor has function signatures to match against.
2. **The contract is archived.** Live counts exclude archived entries.
3. **The index has not yet seen it.** The sync lag is usually a few minutes.
   Check `sep47idx stats --network <network>` for the current lag.

For contract authors: `sep47idx inspect <file.wasm>` shows what the index will
record for a Wasm before it is deployed. See
[For contract authors](contract-authors.md).

## How fresh is the data?

The index syncs ledger by ledger from the Stellar RPC. Lag (the gap between the
latest on-chain ledger and the last ledger the index has processed) is visible in
`/v1/health` and `sep47idx stats`. On a healthy instance the lag is under a
minute. `sep47idx doctor` reports the lag and fails with a configurable
`--max-lag` threshold. See [CLI reference — doctor](cli.md#doctor).

## What is the undeclared gap?

A Wasm whose inferred status is `match` but that declares no SEP at all. Its
interface matches a SEP's rule file, but its author has not added the
`contractmeta!` declaration. The index labels these as `inferred` only and never
promotes them to `declared`. `sep47idx gap --sep 41` lists them. See
[Trust tiers — Undeclared gap](trust-tiers.md).
