# Parse SEP-47 declarations leniently

## Context

SEP-47 permits several `sep` entries and treats their values as one
comma-separated declaration. Real compiler output can contain non-canonical
tokens. Discarding every declaration with one malformed token would lose
otherwise useful claims; silently normalizing malformed tokens would hide
uncertainty.

## Options considered

- Reject the whole declaration unless every token is canonical.
- Normalize recognizable tokens, retain each raw token, and report anomalies.
- Normalize tokens without exposing that the source spelling was unusual.

## Decision

Use lenient normalization by default. Union repeated entries in source order,
deduplicate accepted SEP numbers, preserve every raw token, and attach an
anomaly to accepted non-canonical tokens or rejected tokens. Strict parsing
remains available to callers that need it.

## Consequences

The declared tier remains useful when some tokens are malformed, while callers
can inspect the exact spelling and anomaly rather than treating normalization
as an endorsement. Malformed tokens never create a SEP claim.

## Evidence

- [SEP-47 text](https://github.com/stellar/stellar-protocol/blob/master/ecosystem/sep-0047.md)
- [Parser package](https://github.com/Soroban-CII/soroindex/tree/main/pkg/sepmeta)
- [SEP-47 parser tests](https://github.com/Soroban-CII/soroindex/tree/main/pkg/sepmeta)
- [Parser implementation and conformance tests](https://github.com/Soroban-CII/soroindex/commit/305de6d)
- [Project issue #327](https://github.com/Soroban-CII/soroindex/issues/327)
