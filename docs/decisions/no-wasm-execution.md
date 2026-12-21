# Never execute Wasm

## Context

Contract Wasm comes from the network and is untrusted. Running it inside the
indexer would add an execution environment, resource-exhaustion risks and
contract side effects to a system whose purpose is to catalogue code.

## Options considered

- Invoke or simulate contracts during ingestion.
- Parse bounded custom sections and compare the declared interface to local
  rules, leaving behavior checks to an explicit external verifier.

## Decision

The indexer only parses Wasm and XDR. It never executes Wasm or invokes a
contract. The SEP-41 inferred tier is a static interface comparison. Any
conformance verification is an explicit testnet-only operation outside the
indexing path.

## Consequences

Static results describe the interface only, not runtime behavior or security.
The parser must enforce size and bounds limits. This keeps ingestion
deterministic and prevents a deployed contract from running code during an
indexing operation.

## Evidence

- [Threat model](../threat-model.md)
- [Bounded Wasm parser](https://github.com/Soroban-CII/soroindex/tree/main/pkg/sepmeta)
- [Wasm parser fuzz targets](https://github.com/Soroban-CII/soroindex/blob/main/pkg/sepmeta/fuzz_test.go)
- [Parser and untrusted-input tests](https://github.com/Soroban-CII/soroindex/commit/305de6d)
- [Project issue #327](https://github.com/Soroban-CII/soroindex/issues/327)
