# Response schemas

Every JSON response the HTTP API sends has a published [JSON Schema](https://json-schema.org/draft/2020-12/schema) (draft 2020-12). Use them to validate what you receive before you act on it.

| Schema | Response |
| --- | --- |
| [`contract-page.schema.json`](schemas/contract-page.schema.json) | `GET /v1/contracts` |
| [`contract-lookup.schema.json`](schemas/contract-lookup.schema.json) | `GET /v1/contracts?ids=...` |
| [`contract-detail.schema.json`](schemas/contract-detail.schema.json) | `GET /v1/contracts/{id}` |
| [`contract-history.schema.json`](schemas/contract-history.schema.json) | `GET /v1/contracts/{id}/history` |
| [`wasm-detail.schema.json`](schemas/wasm-detail.schema.json) | `GET /v1/wasm/{hash}` |
| [`sep-page.schema.json`](schemas/sep-page.schema.json) | `GET /v1/seps` |
| [`stats.schema.json`](schemas/stats.schema.json) | `GET /v1/stats` |
| [`toolchain-stats.schema.json`](schemas/toolchain-stats.schema.json) | `GET /v1/stats/toolchains` |
| [`stats-history.schema.json`](schemas/stats-history.schema.json) | `GET /v1/stats/history` |
| [`rules.schema.json`](schemas/rules.schema.json) | `GET /v1/rules` |
| [`health.schema.json`](schemas/health.schema.json) | `GET /v1/health` |
| [`networks.schema.json`](schemas/networks.schema.json) | `GET /v1/networks` |
| [`version-change.schema.json`](schemas/version-change.schema.json) | the `data` of each `GET /v1/events/upgrades` event |
| [`error.schema.json`](schemas/error.schema.json) | every 4xx and 5xx response |

Each file is self-contained: shared shapes such as `ContractSummary` and `ClaimDetail` sit in its own `$defs`, so one file is all a validator needs. Each `$id` is the URL the file is served from on this site's `latest` version.

## How they are kept true

The schemas are in the repository under `docs/schemas/`, and `go test` holds them to what the server sends:

- every golden API snapshot in `internal/api/testdata/snapshots` validates against its schema (`TestSnapshotsMatchPublishedSchemas`);
- `FuzzRouter` validates every 200 and every error it provokes, and the data of every upgrade event, against the schema for that route;
- `TestUpgradesSSEStreaming` validates each upgrade event it reads;
- `TestSchemasMatchOpenAPI` (in `internal/apiref`) checks each file against its component in [`openapi.yaml`](https://github.com/Soroban-CII/soroindex/blob/main/docs/openapi.yaml): the same properties, required properties, types (null included), enums and array items. The [HTTP API reference](api.md) is rendered from that document.

The tests validate against a closed form of each schema, where an object may not carry a property its schema does not list. A field the server sends but the schemas do not document fails the build.

## What a schema does not promise

- **Additive changes.** The published files leave objects open (no `additionalProperties: false`), so a field added in a later release does not break your validator. Do not rely on an object having *only* the listed properties.
- **Trust.** A response that validates is well formed. It says nothing about the contract it describes: which trust tier a claim belongs to is in the claim itself. See [trust tiers](trust-tiers.md).
- **Verification.** A `verified` result with verdict `pass` means the conformance suite's checks passed on that Wasm. It is not a security audit.

## Validating a response

With [check-jsonschema](https://github.com/python-jsonschema/check-jsonschema) 0.38.2, the version CI uses for rule files, against the repository's own golden snapshots:

```console
$ check-jsonschema --schemafile docs/schemas/contract-detail.schema.json internal/api/testdata/snapshots/contract_token.json
ok -- validation done
$ check-jsonschema --check-metaschema docs/schemas/*.schema.json
ok -- validation done
```

Any draft 2020-12 validator works the same way on a response you fetched.
