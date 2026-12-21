# Use one SQLite file per network

## Context

The index is read frequently by the API and CLI, while sync writes a single
network's ledger stream. Mainnet and testnet have independent ledgers,
passphrases, sync positions and archival states.

## Options considered

- Store all networks in one database with a network discriminator on every
  indexed row.
- Keep one SQLite database file for each network.
- Require a network database service.

## Decision

Use one SQLite database file per network. The database records its passphrase,
refuses to open for a different configured network, and is migrated in a
transaction. The API opens it read-only.

## Consequences

Network state cannot be mixed by an omitted row predicate. Operators can back
up, restore, migrate and serve each network independently. SQLite keeps normal
operation self-contained and does not add a server dependency.

## Evidence

- [Store package](https://github.com/Soroban-CII/soroindex/tree/main/internal/store)
- [Initial schema migration](https://github.com/Soroban-CII/soroindex/blob/main/migrations/0001_init.sql)
- [Self-hosting and backup guidance](../self-hosting.md)
- [Store implementation](https://github.com/Soroban-CII/soroindex/commit/53f57a6)
- [Project issue #327](https://github.com/Soroban-CII/soroindex/issues/327)
