# Track CAP-85 executable references

## Context

CAP-85 lets a contract instance use an external executable reference whose
owner's tag entry points to Wasm. Updating that tag changes the code used by
every contract that references it without changing each instance entry.

## Options considered

- Treat each external-reference instance as unresolved or omit it.
- Resolve and store the owner/tag mapping, then update every referencing
  contract when the mapping changes.
- Record only the owner's latest tag value without preserving per-contract
  version history.

## Decision

Store `(owner, tag)` in `exec_refs`. Resolve it to the current Wasm hash, and
when that mapping changes, version exactly the contracts that currently point
to that reference. An unresolved or archived reference has no current claims
or matches.

## Consequences

An owner update correctly fans out to all and only its current dependents.
History records the resolved hash and reference identity at each version.
Missing reference data is reported as unresolved rather than inferred.

## Evidence

- [CAP-85](https://github.com/stellar/stellar-protocol/blob/master/core/cap-0085.md)
- [Reference update path](https://github.com/Soroban-CII/soroindex/blob/main/internal/ingest/apply.go)
- [Reference fan-out diagram](../assets/architecture/exec-ref-fanout.svg)
- [Recorded and synthetic reference tests](https://github.com/Soroban-CII/soroindex/blob/main/internal/ingest/protocol30_test.go)
- [Executable-reference implementation](https://github.com/Soroban-CII/soroindex/commit/5e9290e)
- [Project issue #327](https://github.com/Soroban-CII/soroindex/issues/327)
