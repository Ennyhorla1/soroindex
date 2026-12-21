# Keep trust tiers separate

## Context

SEP metadata is a contract's declaration, not proof that its interface or
behavior meets the declared standard. A matching spec is also not a behavior
test. SACs implement SEP-41 by protocol definition rather than by a Wasm
declaration.

## Options considered

- Combine declarations, inferred interface matches and test results into one
  `implements` status.
- Keep each evidence source in a separate tier and return them independently.

## Decision

Keep `declared`, `inferred`, `verified` and `protocol` separate. A Wasm spec
match never becomes a declaration; a SAC never appears as declared; verification
requires both a declaration and a passing test on the exact Wasm hash.

## Consequences

Clients must choose which evidence they need and cannot interpret one tier as
another. The API can expose disagreement without making a stronger claim than
the evidence supports. Verification becomes stale after an upgrade.

## Evidence

- [Trust-tier definitions](../trust-tiers.md)
- [Store filter implementation](https://github.com/Soroban-CII/soroindex/blob/main/internal/store/catalog.go)
- [API snapshots for the tiers](https://github.com/Soroban-CII/soroindex/tree/main/internal/api/testdata/snapshots)
- [Project issue #327](https://github.com/Soroban-CII/soroindex/issues/327)
- [Initial repository scaffold](https://github.com/Soroban-CII/soroindex/commit/1270451)
