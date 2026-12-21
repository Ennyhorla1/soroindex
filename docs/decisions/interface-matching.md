# Match interface functions by ordered types

## Context

The Soroban spec records function names, parameter names and types. Parameter
names can differ without changing the callable interface, while changing a
parameter type or its position changes the interface a caller must satisfy.

## Options considered

- Require exact function and parameter names as well as types.
- Match function names and ordered input/output types, ignoring parameter names.
- Match only function names and ignore types.

## Decision

Match by function name and ordered input/output types. Parameter names do not
participate. A type alternative is accepted only when the rule explicitly lists
it.

## Consequences

Renaming a parameter does not create a false mismatch. A type or ordering
difference remains visible as a mismatch, and rule files state accepted
compatibility variants explicitly.

## Evidence

- [SEP-41 rule file](https://github.com/Soroban-CII/soroindex/blob/main/rules/sep-0041.json)
- [Matcher package and tests](https://github.com/Soroban-CII/soroindex/tree/main/internal/match)
- [Negative matcher fixtures](https://github.com/Soroban-CII/soroindex/commit/3d0c75a)
- [Project issue #327](https://github.com/Soroban-CII/soroindex/issues/327)
