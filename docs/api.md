# HTTP API

> Machine-readable spec: [docs/openapi.yaml](openapi.yaml) (OpenAPI 3.1.0)

The server implements all `/v1` endpoints and opens the index read-only. Start it
with `sep47idx serve`. It serves JSON, and contract listings as CSV on request
([CSV listings](#csv-listings)). It enables GET CORS. POST and other write
methods return a JSON error. `--rate-limit` sets requests per minute per peer IP;
0 disables it. Forwarding headers do not override the peer address.

By default, the server sends `Access-Control-Allow-Origin: *` and allows
`GET, OPTIONS`, preserving public read-only access. To restrict browser access,
pass a comma-separated exact origin list:

```sh
sep47idx serve --cors-allowed-origins 'https://app.example,https://admin.example'
```

The same value can be set with `SEP47IDX_CORS_ALLOWED_ORIGINS`; a command-line
flag takes precedence. Origins include the scheme and any non-default port, and
must not include a path. With an allow-list, only a listed `Origin` receives
`Access-Control-Allow-Origin`, and responses include `Vary: Origin`. Other
origins receive no CORS grant.

Preflight `OPTIONS` requests return `204 No Content` with an empty body. For a
listed origin, the response allows `GET, OPTIONS` and echoes requested header
names in `Access-Control-Allow-Headers`, including headers such as
`If-None-Match`. The preflight response also varies on
`Access-Control-Request-Method` and `Access-Control-Request-Headers`. The API
does not enable credentialed CORS.

Contract IDs must be full `C...` strkeys. Wasm hashes must be 64 lowercase hex
characters. Invalid input returns 400; absent resources return 404. Unknown
paths return 404. Collections return 200 with an empty array when nothing matches.
Errors use `{"error":{"code":"not_found|bad_request|rate_limited|internal","message":"..."}}`.

### Error codes and statuses

The API uses the following code/status pairs. Examples were captured from
`go test ./internal/api -run TestDocumentedErrorExamples -v` against fixture
databases:

| Code | HTTP status | When returned | Captured request and response |
| --- | --- | --- | --- |
| `not_found` | 404 Not Found | The requested endpoint or contract is absent. | `GET /v2/contracts` → `{"error":{"code":"not_found","message":"endpoint not found"}}` |
| `bad_request` | 400 Bad Request | A query parameter, identifier, or filter is invalid. | `GET /v1/health?extra=1` → `{"error":{"code":"bad_request","message":"health takes no query parameters"}}` |
| `bad_request` | 405 Method Not Allowed | The request uses a method other than GET. | `POST /v1/health` → `{"error":{"code":"bad_request","message":"only GET is supported"}}` |
| `rate_limited` | 429 Too Many Requests | The peer IP exceeds the configured per-minute request limit. | With `--rate-limit 1`, the second `GET /v1/stats` from one IP → `{"error":{"code":"rate_limited","message":"request limit exceeded"}}` |
| `internal` | 500 Internal Server Error | The index cannot read or encode its own data, or an endpoint fails internally. | `GET /v1/health` with malformed stored sync progress → `{"error":{"code":"internal","message":"invalid sync progress"}}` |
| `internal` | 503 Service Unavailable | The live ledger tip is unavailable or behind the index. | `GET /v1/health` when the RPC request fails → `{"error":{"code":"internal","message":"latest ledger unavailable"}}` |

Error responses do not expose provider or database details. The `internal` code
uses both 500 and 503: the status distinguishes an internal processing failure
from an unavailable dependency.

A server started with one `--db` serves that network. If it is started with
`--db mainnet=<path>,testnet=<path>`, every endpoint requires
`network=mainnet` or `network=testnet`; omitting it, repeating it or naming an
unknown network returns 400. A single-network server also accepts `network`
with its own name. The parameter is validated before the endpoint runs and is
not passed to handlers that otherwise reject query parameters.

## Queries and pagination

Every endpoint, its parameters, responses and response fields are listed in
the [reference](#reference) below, which is generated from
[openapi.yaml](openapi.yaml).

Pages default to 50 rows, at most 500. Pass `next_cursor` back unchanged with the
same filters; null means the end. Cursors are opaque base64url values. History
cursors are scoped to the contract. Pagination observes current data on each
request; it does not hold a snapshot across separate requests.

### Cursor lifetime

A `/v1/contracts`, `/v1/wasm/{hash}` and gap cursor is a keyset position (the
last contract ID returned) stamped with the cursor format version, the database
schema version of the binary that issued it, a digest of the loaded ruleset
versions, and a checksum. It has no expiry time. While the index syncs, rows
committed between requests never make a page repeat or skip a row that already
existed when paging started: new contracts sort into place and appear only if
they sort after the cursor.

A cursor stops working when the binary is upgraded to a new schema or cursor
format, or when a ruleset version changes. The server then answers `400` with
code `bad_request` and the message `cursor is from another schema or ruleset
version; restart paging without a cursor`. Drop the cursor and start again. An
edited or malformed cursor, including one whose checksum fails, answers `400`
with only `invalid cursor`. The checksum catches edits and corruption; it is not a
secret, and a cursor holds nothing but a public contract ID. Contract history
cursors have their own format and are not covered by this stamp. A bad history
or `/v1/seps` cursor answers `400` `bad_request` with `invalid identifier, filter
or cursor`.

Use a cursor only to fetch the next page of the query that returned it, and do
not store it for later: an upgrade can invalidate it at any time, so be ready to
restart from the first page. The server does not check that the filters are
unchanged. A `/v1/contracts` cursor sent with different filters is accepted and
returns only the matches that sort after its contract ID, silently skipping the
rest.

`last_protocol` (in `/v1/health` and `/v1/stats`) is the protocol version the
last indexed ledger closed under. It is `null` until a sync batch records one, so
a seed-only index reports `null`. The other health fields keep their meaning.

Each inferred result (`claims[].inferred` in contract detail, and each entry of
`interface_matches` in `/v1/wasm/{hash}`) carries `matched_version`: the newest
SEP version, as a `ruleset_version`, whose interface the Wasm implements. Each
version is checked against its own types only. It is `null` when no shipped
version matches, when the status is `no_spec`, or when the Wasm was analyzed
before migration 0002 stored its functions. It never changes `status`. For
example, a token with `transfer.to: Address` has `status: match` against
`sep41-v0.5.2` and `matched_version: sep41-v0.3.0`. See
[Writing a rule file](rule-files.md#historical-versions-and-matched_version).

Inferred results use loaded rule versions. SACs belong to the protocol tier and
never satisfy declared or inferred filters. Verified filtering requires a current
hash, a declaration and the latest passing result. Old-code results remain in
history with `stale: true`. Never-run results are null. A pass means the suite's
checks passed; it is not a security audit. No verifier execution ships in this build.

## Conditional requests

Every successful `GET` under `/v1` (and the `/contracts` alias) carries a strong
`ETag`. It is a hash of the network, path, query string, the index's last synced
ledger, the parser version and every loaded ruleset version, so it changes
whenever the index advances or its rules change, and it is computed without
hashing the body. Send it back as `If-None-Match`; a match returns `304 Not
Modified` with no body. A weak form (`W/"..."`), a list of tags and `*` also match
(the weak comparison RFC 9110 requires for `If-None-Match`); a stale, unquoted or
malformed value gets a normal `200`. A CSV listing has a tag of its own, derived
from the JSON tag and the CSV media type, so a JSON tag never revalidates a CSV
body or the reverse.

Error responses carry no `ETag`. `/v1/health` (it reports the live RPC tip),
`/v1/networks`, `/v1/events/upgrades` (a stream) and `/v1/stats/history` (it
serves report data built into the binary, which the index position does not
track) are not tagged.

### Cache-Control

| Route | `Cache-Control` |
| --- | --- |
| `/v1/contracts`, `/contracts` | `public, max-age=N` |
| `/v1/contracts/{id}`, `/v1/contracts/{id}/history` | `public, max-age=N` |
| `/v1/wasm/{hash}` | `public, max-age=N` |
| `/v1/seps`, `/v1/stats`, `/v1/stats/toolchains` | `public, max-age=N` |
| `/v1/health` | `no-store` |
| `/v1/events/upgrades` | `no-store` |
| `/metrics`, unknown paths and error responses | `no-store` |

`N` is `serve --cache-max-age` in seconds (`SEP47IDX_CACHE_MAX_AGE`, or
`cache-max-age` in the config file). The default is `10s`, the sync
`--interval` in the [self-hosting units](self-hosting.md#systemd-units); set it
to your own poll interval. `0` sends `no-cache`, so caches must revalidate with
the `ETag`. A `304` carries the same `Cache-Control` as the `200`.

Responses differ by network. The network is selected by the `network` query
parameter, which is part of the URL and therefore of the cache key, and
cacheable responses name it in `X-Index-Network`. A shared cache also stores
the other headers of a response, including `X-Request-ID` and, with
`--rate-limit`, the `RateLimit-*` values.

Captured from the test fixture server (`/v1/seps`, last ledger 100), not from
testnet:

```text
GET /v1/seps
200 OK  ETag: "1d50c2e12c44c5dea3ac67030014b428"  Content-Type: application/json  (232 bytes)
GET /v1/seps  If-None-Match: "1d50c2e12c44c5dea3ac67030014b428"
304 Not Modified  ETag: "1d50c2e12c44c5dea3ac67030014b428"  (0 bytes)
```

## Bulk lookup

`GET /v1/contracts?ids=C...,C...` returns the summaries of up to 100 contracts
in one request, for clients such as wallets that check every token a user holds.

- Every entry is validated as a full `C...` contract strkey before any query.
  One invalid entry fails the whole request with 400, and the message gives its
  1-based position, not the input. Duplicates collapse to their first position.
- More than 100 entries returns 400. Exactly 100 is accepted.
- `ids` cannot be combined with `implements`, `implements_any`, `tier`, `kind`,
  `limit` or `cursor`. Mixing them would leave it unclear whether an absent ID is
  unknown or only filtered out.
- `contracts` holds the found contracts in request order, in the same summary
  shape as a `/v1/contracts` page. Archived contracts are included with
  `archived: true`.
- `not_found` lists every requested ID the index does not know. No ID is
  dropped silently. The response also carries `parser_version` and
  `as_of_ledger`.
- Rate limiting charges one request per started block of 10 IDs: a 1-10 ID
  lookup costs 1 and a 100-ID lookup costs 10. A lookup that costs more than
  the whole `--rate-limit` budget is charged the whole budget, so it can still
  run once per minute.

The lookup reports what the index stores. It does not filter by tier. Use the
contract detail endpoint, or a filtered list, for claims.

## CSV listings

`GET /v1/contracts` (and `/contracts`) and the contract listing of
`GET /v1/wasm/{hash}` are also served as CSV, so a listing loads into a
spreadsheet without a script.

- **Negotiation.** CSV is sent when the `Accept` header gives `text/csv` a
  higher quality than `application/json`. Each type takes the q-value of the
  most specific range that matches it: `text/csv`, then `text/*`, then `*/*`.
  No `Accept` header, `*/*`, or a tie such as `text/csv, application/json` gets
  JSON, so JSON stays the default. Listing responses carry `Vary: Accept`.
- **Columns.** The columns and values are those of `sep47idx query --csv`, in
  the same order: `contract_id,kind,wasm_hash,exec_ref_owner,exec_ref_tag,archived,tier`.
  A missing Wasm hash or reference is an empty field, and `archived` is `true`
  or `false`. `tier` is the tier the listing was filtered by. It is empty in the
  Wasm listing, which is by hash rather than by tier.
- **Format.** The format is RFC 4180: `Content-Type: text/csv; charset=utf-8; header=present`,
  CRLF line ends, and one header row. A field that holds a comma, a double quote
  or a line break is quoted, with inner quotes doubled.
- **Raw tag values.** `exec_ref_tag` is chosen by the owner of the reference and
  is written as stored. A spreadsheet may read a tag that starts with `=`, `+`,
  `-` or `@` as a formula, so import the column as text.
- **Pagination.** A CSV body has no `next_cursor`. When another page exists,
  the response carries `Link: <target>; rel="next"` (RFC 8288). The target is
  relative to the request URL: the same path and query, with `cursor` set to
  the next cursor and `network` set to the network served. The last page has no
  `Link` header. Every page starts with the header row.
- **Exceptions.** A bulk lookup (`ids`) and every error response stay JSON,
  whatever `Accept` asks for.

## Stellar Asset Contracts

Stellar Asset Contracts (SACs) are in the `protocol` tier only. The index
records the asset a SAC wraps from the `name` field of the METADATA entry the
protocol writes into the SAC's instance storage: `native`, or `CODE:ISSUER`.

- **Finding the contract for an asset.** `GET /v1/contracts?sac_asset=native`
  or `?sac_asset=USDC:G...` lists the SACs for that asset. The value must be
  `native`, or a code of 1 to 12 ASCII letters and digits, a colon and a G…
  account strkey. Anything else returns 400 before any query runs. Matching is
  exact, and asset codes are case-sensitive. An omitted `tier` becomes
  `protocol`. Any other `tier` returns 400, because no other tier holds SACs.
  `archived`, `kind`, `limit` and `cursor` combine as usual. An asset with no
  SAC returns 200 with an empty list.
- **Breakdown in stats.** `GET /v1/stats` has a `sac` object over live SACs.
  `native`, `issued` (`CODE:ISSUER`) and `unknown` add up to
  `adoption.LiveSAC`. `top_issuers` lists the ten issuers with the most live
  SACs (one SAC per asset code), most first, ties ordered by issuer.
- **Unknown assets.** A SAC whose asset name the index did not record counts
  as `unknown` and matches no `sac_asset` value. The index does not guess an
  asset.

## Matched versions

Inferred results carry `matched_version`: the newest version of the SEP whose own
interface the Wasm implements, checked strictly against each shipped version's types.
A token whose `transfer` takes `MuxedAddress` implements `sep41-v0.5.2`. One that
takes `Address` still matches the current SEP-41 rule file, but implements
`sep41-v0.3.0`.

- **Filter.** `GET /v1/contracts?tier=inferred&implements=41&matched_version=sep41-v0.5.2`
  lists the tokens that accept `MuxedAddress`. The value must be a version this server
  has a rule file for, current or historical (`rules/` and `rules/history/`). Anything
  else returns 400 before any query runs. Matching is exact.
- **Tier.** The filter narrows the inferred tier: the contract's current Wasm must
  match the version's SEP under the loaded rule file. An omitted `tier` becomes
  `inferred`. Any other `tier`, or `sac_asset`, returns 400.
- **Stored with each verdict.** The version is stored with each verdict
  (`interface_matches.matched_version`, migration 0010), so the filter walks the
  contracts primary key and looks up each verdict by its primary key. Verdicts written
  before migration 0010 carry no version and match nothing until
  `sep47idx sync --recompute` fills them in. `--recompute` also corrects stored
  versions after a release adds a historical rule file.
- **Detail responses.** Contract and Wasm detail still compute `matched_version` when
  they are read, from the rule files of the binary that serves them.

## Toolchain statistics

`GET /v1/stats/toolchains` buckets the code the index measures by the `rsver`,
`rssdkver` and `cliver` meta values that the Soroban toolchain writes. Measured
code is the same population as `adoption` in `/v1/stats`: live `wasm` and
resolved `wasm_ref` contracts whose current Wasm was parsed. Counts come from
stored `meta_json`.

- Each bucket counts unique Wasm hashes and live contracts, side by side,
  because factory deployments inflate per-contract numbers.
- `declaring_*` counts code that declares any SEP. `sep41_match_*` counts code
  whose inferred SEP-41 status is `match` under the loaded rule file, named in
  `sep41_ruleset_version` (null when no SEP-41 rule file is loaded).
- `*_pct_*` values are percentages of the bucket's own hashes or contracts,
  rounded to two decimals.
- `unknown` covers a missing key, an empty value, a value longer than 64 bytes,
  or one with control characters or invalid UTF-8. `multiple` covers code whose
  meta gives the key more than one distinct value. The index does not pick one.
- Values are reported as written, including any `#commit` suffix.

The `wasm_ref` detail carries `{owner, tag}`. Unresolved references have a null
Wasm hash and no fabricated claims. Archival preserves details and history while
excluding the contract from live lists and counts.

## Adoption history

`GET /v1/stats/history` serves the adoption trend that `sep47idx phase0` recorded
for the network: each run's declaration rates by hash and by contract, and each
SEP's declared and inferred counts. It does not read the index.

- **Source.** The runs come from the Phase 0 report committed with the server's
  build and embedded in the binary: `report/<network>-trend.json`, or
  `report/<network>-summary.json` as a single run when the trend file has not been
  written yet. `source` names the file. When the report has neither, the response
  is `200` with `"source": null` and an empty `series`. A server picks up new runs
  when it is rebuilt.
- **One series per method.** Every point keeps the method, parser version and
  ruleset versions it was measured with. Runs with different methods go in
  different series, in the order each method first ran, with runs oldest first, so
  a chart never draws one line across a change of method. `ADOPTION.md` splits its
  trend tables the same way (`phase0.TrendSeries`).
- **Not measured is null.** A SEP's `inferred` is null when that run loaded no rule
  file for the SEP, so "not measured" never reads as zero.
- **No `ETag`.** A rebuilt server can serve a different history at the same index
  position, so the response is never tagged and `If-None-Match` always gets a
  `200`.
- Only `network` is accepted. Any other parameter returns 400.

<!-- BEGIN API reference: generated from docs/openapi.yaml by `make api-reference`; do not edit by hand -->
## Reference

This section is generated from [openapi.yaml](openapi.yaml) (OpenAPI 3.1.0). Edit the spec, then run `make api-reference`; CI fails when this section and the spec disagree.

| Endpoint | Summary |
| --- | --- |
| `GET /v1/contracts` | List contracts satisfying the given filters |
| `GET /contracts` | Alias for /v1/contracts |
| `GET /v1/contracts/{id}` | Retrieve full detail for one contract |
| `GET /v1/contracts/{id}/history` | Claims for every Wasm version of a contract |
| `GET /v1/wasm/{hash}` | Parsed meta, claims, anomalies, and interface matches for one Wasm hash |
| `GET /v1/networks` | Networks this server serves |
| `GET /v1/seps` | Live contract counts per SEP number and trust tier |
| `GET /v1/stats` | Stored adoption numbers, anomalies, and sync state |
| `GET /v1/stats/toolchains` | Toolchain versions of the measured code, with declaration and SEP-41 match rates |
| `GET /v1/stats/history` | Adoption trend recorded by phase0, one series per census method |
| `GET /v1/rules` | The rule files this server loaded and matches against |
| `GET /v1/health` | Network, last indexed ledger, fresh RPC tip, and sync lag |
| `GET /v1/events/upgrades` | Server-Sent Events stream of contract version upgrades |

### `GET /v1/contracts`

List contracts satisfying the given filters.

Returns current (non-archived) contracts unless `archived` says otherwise. The `tier`
parameter selects the evidence level. `implements` requires every listed SEP (AND);
`implements_any` requires at least one (OR). Both together require the AND list and at
least one OR entry. `ids` switches to a bulk lookup of up to 100 contracts and cannot be
combined with any other parameter except `network`. `/contracts` is an alias for this
endpoint.

A listing is JSON unless the `Accept` header prefers `text/csv` to `application/json`;
then it is CSV with the columns of `sep47idx query --csv`, and the next page is in the
`Link` header. A bulk lookup and every error stay JSON.

| Parameter | In | Type | Required | Description |
| --- | --- | --- | --- | --- |
| `implements` | query | string; example `41` | no | Comma-separated SEP numbers; contract must implement all of them (AND) |
| `implements_any` | query | string; example `41,46` | no | Comma-separated SEP numbers; contract must implement at least one (OR) |
| `tier` | query | string: `declared`, `inferred`, `verified`, `protocol`; default `declared` | no | Trust tier to query. Default is `declared`, or `protocol` when `sac_asset` is given, or `inferred` when `matched_version` is given. |
| `kind` | query | string: `wasm`, `wasm_ref`, `sac` | no | Filter by executable kind |
| `archived` | query | string: `true`, `false`; default `false` | no | `true` lists archived contracts only; `false` (the default) lists live contracts only |
| `exec_ref_owner` | query | string; pattern `^C[A-Z2-7]{55}$` | no | Only contracts whose CAP-85 executable reference is owned by this contract (full C… strkey) |
| `expiring_before` | query | integer; 0 to 4294967295 | no | Only contracts whose `live_until_ledger` is less than this ledger, that is, archived before it |
| `sac_asset` | query | string; example `native` | no | Only Stellar Asset Contracts for this asset: `native`, or `CODE:ISSUER` with a 1–12 character code of ASCII letters and digits and a G… account strkey, as the protocol writes it in the SAC's METADATA. Matching is exact and case-sensitive. SACs are only in the `protocol` tier, which an omitted `tier` becomes; any other `tier` is a 400. A SAC whose asset name the index did not record matches no value. |
| `matched_version` | query | string; example `sep41-v0.5.2` | no | Only contracts whose current Wasm matches this version's SEP under the loaded rule file and whose newest implemented version of that SEP is this one, for example `sep41-v0.5.2` (`transfer` takes `MuxedAddress`) or `sep41-v0.3.0` (`transfer` takes `Address`). It must be a version this server has a rule file for, current or historical; anything else is a 400. It narrows the `inferred` tier, which an omitted `tier` becomes; any other `tier`, or `sac_asset`, is a 400. Verdicts stored before migration 0010 carry no version and match nothing until `sep47idx sync --recompute` fills them in. |
| `limit` | query | integer; 1 to 500; default `50` | no | Page size, 1–500. Default 50. |
| `cursor` | query | string | no | Opaque base64url continuation token from `next_cursor` |
| `ids` | query | string | no | Comma-separated contract IDs (full C… strkeys) for a bulk lookup, at most 100. One invalid entry fails the request with 400 naming its 1-based position. Duplicates collapse to their first position. |
| `network` | query | string: `mainnet`, `testnet` | no | `mainnet` or `testnet`. Required, exactly once, when the server was started with more than one database; a single-network server also accepts its own name. |

| Status | Meaning | Body |
| --- | --- | --- |
| 200 | Page of matching contracts, or the bulk lookup result when `ids` is given | `ContractPage` or `ContractLookup`; string (`text/csv`); header `Link`; header `Vary` |
| 400 | Invalid parameter or cursor | `Error` |
| 429 | `serve --rate-limit` is set and this client IP used its per-minute budget | `Error`; header `Retry-After` |
| 500 | Internal server error | `Error` |

### `GET /contracts`

Alias for /v1/contracts.

Same handler, parameters and responses as `/v1/contracts`, including CSV listings.

| Parameter | In | Type | Required | Description |
| --- | --- | --- | --- | --- |
| `implements` | query | string; example `41` | no | Comma-separated SEP numbers; contract must implement all of them (AND) |
| `implements_any` | query | string; example `41,46` | no | Comma-separated SEP numbers; contract must implement at least one (OR) |
| `tier` | query | string: `declared`, `inferred`, `verified`, `protocol`; default `declared` | no | Trust tier to query. Default is `declared`, or `protocol` when `sac_asset` is given, or `inferred` when `matched_version` is given. |
| `kind` | query | string: `wasm`, `wasm_ref`, `sac` | no | Filter by executable kind |
| `archived` | query | string: `true`, `false`; default `false` | no | `true` lists archived contracts only; `false` (the default) lists live contracts only |
| `exec_ref_owner` | query | string; pattern `^C[A-Z2-7]{55}$` | no | Only contracts whose CAP-85 executable reference is owned by this contract (full C… strkey) |
| `expiring_before` | query | integer; 0 to 4294967295 | no | Only contracts whose `live_until_ledger` is less than this ledger, that is, archived before it |
| `sac_asset` | query | string; example `native` | no | Only Stellar Asset Contracts for this asset: `native`, or `CODE:ISSUER` with a 1–12 character code of ASCII letters and digits and a G… account strkey, as the protocol writes it in the SAC's METADATA. Matching is exact and case-sensitive. SACs are only in the `protocol` tier, which an omitted `tier` becomes; any other `tier` is a 400. A SAC whose asset name the index did not record matches no value. |
| `matched_version` | query | string; example `sep41-v0.5.2` | no | Only contracts whose current Wasm matches this version's SEP under the loaded rule file and whose newest implemented version of that SEP is this one, for example `sep41-v0.5.2` (`transfer` takes `MuxedAddress`) or `sep41-v0.3.0` (`transfer` takes `Address`). It must be a version this server has a rule file for, current or historical; anything else is a 400. It narrows the `inferred` tier, which an omitted `tier` becomes; any other `tier`, or `sac_asset`, is a 400. Verdicts stored before migration 0010 carry no version and match nothing until `sep47idx sync --recompute` fills them in. |
| `limit` | query | integer; 1 to 500; default `50` | no | Page size, 1–500. Default 50. |
| `cursor` | query | string | no | Opaque base64url continuation token from `next_cursor` |
| `ids` | query | string | no | Comma-separated contract IDs (full C… strkeys) for a bulk lookup, at most 100. One invalid entry fails the request with 400 naming its 1-based position. Duplicates collapse to their first position. |
| `network` | query | string: `mainnet`, `testnet` | no | `mainnet` or `testnet`. Required, exactly once, when the server was started with more than one database; a single-network server also accepts its own name. |

| Status | Meaning | Body |
| --- | --- | --- |
| 200 | Page of matching contracts, or the bulk lookup result when `ids` is given | `ContractPage` or `ContractLookup`; string (`text/csv`); header `Link`; header `Vary` |
| 400 | Invalid parameter or cursor | `Error` |
| 429 | `serve --rate-limit` is set and this client IP used its per-minute budget | `Error`; header `Retry-After` |
| 500 | Internal server error | `Error` |

### `GET /v1/contracts/{id}`

Retrieve full detail for one contract.

Returns the contract's current claims across all tiers, its full version history,
archival status, and executable reference when `kind` is `wasm_ref`.
Takes only `network`.

| Parameter | In | Type | Required | Description |
| --- | --- | --- | --- | --- |
| `id` | path | string; pattern `^C[A-Z2-7]{55}$` | yes | Full C… strkey (56 characters) |
| `network` | query | string: `mainnet`, `testnet` | no | `mainnet` or `testnet`. Required, exactly once, when the server was started with more than one database; a single-network server also accepts its own name. |

| Status | Meaning | Body |
| --- | --- | --- |
| 200 | Contract detail | `ContractDetail` |
| 400 | Invalid parameter or cursor | `Error` |
| 404 | Resource not found | `Error` |
| 429 | `serve --rate-limit` is set and this client IP used its per-minute budget | `Error`; header `Retry-After` |
| 500 | Internal server error | `Error` |

### `GET /v1/contracts/{id}/history`

Claims for every Wasm version of a contract.

Returns each version range with the claims active at that time. Old verifications
appear with `stale: true`. Pagination is scoped to the contract.

| Parameter | In | Type | Required | Description |
| --- | --- | --- | --- | --- |
| `id` | path | string; pattern `^C[A-Z2-7]{55}$` | yes | Full C… strkey (56 characters) |
| `limit` | query | integer; 1 to 500; default `50` | no | Page size, 1–500. Default 50. |
| `cursor` | query | string | no | Opaque base64url continuation token from `next_cursor` |
| `network` | query | string: `mainnet`, `testnet` | no | `mainnet` or `testnet`. Required, exactly once, when the server was started with more than one database; a single-network server also accepts its own name. |

| Status | Meaning | Body |
| --- | --- | --- |
| 200 | Paged version history | `HistoryDetail` |
| 400 | Invalid parameter or cursor | `Error` |
| 404 | Resource not found | `Error` |
| 429 | `serve --rate-limit` is set and this client IP used its per-minute budget | `Error`; header `Retry-After` |
| 500 | Internal server error | `Error` |

### `GET /v1/wasm/{hash}`

Parsed meta, claims, anomalies, and interface matches for one Wasm hash.

`limit` and `cursor` page through `contracts`, the current live users of the Wasm.

When the `Accept` header prefers `text/csv` to `application/json`, the response is that
contract listing alone, as CSV with the columns of `sep47idx query --csv` (`tier` is
empty: the listing is by hash, not by tier), and the next page is in the `Link` header.
Errors stay JSON.

| Parameter | In | Type | Required | Description |
| --- | --- | --- | --- | --- |
| `hash` | path | string; pattern `^[0-9a-f]{64}$` | yes | 64 lowercase hex characters |
| `limit` | query | integer; 1 to 500; default `50` | no | Page size, 1–500. Default 50. |
| `cursor` | query | string | no | Opaque base64url continuation token from `next_cursor` |
| `network` | query | string: `mainnet`, `testnet` | no | `mainnet` or `testnet`. Required, exactly once, when the server was started with more than one database; a single-network server also accepts its own name. |

| Status | Meaning | Body |
| --- | --- | --- |
| 200 | Wasm evidence record, or its contract listing as CSV | `WasmDetail`; string (`text/csv`); header `Link`; header `Vary` |
| 400 | Invalid parameter or cursor | `Error` |
| 404 | Resource not found | `Error` |
| 429 | `serve --rate-limit` is set and this client IP used its per-minute budget | `Error`; header `Retry-After` |
| 500 | Internal server error | `Error` |

### `GET /v1/networks`

Networks this server serves.

Lists every served network with its passphrase, last synced ledger and
parser version, sorted by network name. Takes no query parameters and
does not need `network`, so a client of a multi-network server can
call it first. Reads only the stores, never the RPC.

| Status | Meaning | Body |
| --- | --- | --- |
| 200 | Served networks | `Networks` |
| 400 | Invalid parameter or cursor | `Error` |
| 500 | Internal server error | `Error` |

### `GET /v1/seps`

Live contract counts per SEP number and trust tier.

| Parameter | In | Type | Required | Description |
| --- | --- | --- | --- | --- |
| `limit` | query | integer; 1 to 500; default `50` | no | Page size, 1–500. Default 50. |
| `cursor` | query | string | no | Opaque base64url continuation token from `next_cursor` |
| `network` | query | string: `mainnet`, `testnet` | no | `mainnet` or `testnet`. Required, exactly once, when the server was started with more than one database; a single-network server also accepts its own name. |

| Status | Meaning | Body |
| --- | --- | --- |
| 200 | SEP count rows | `SepPage` |
| 400 | Invalid parameter or cursor | `Error` |
| 429 | `serve --rate-limit` is set and this client IP used its per-minute budget | `Error`; header `Retry-After` |
| 500 | Internal server error | `Error` |

### `GET /v1/stats`

Stored adoption numbers, anomalies, and sync state.

Stored adoption, undeclared gap, anomaly token counts, archival, the last indexed
ledger and its protocol. Takes only `network`.

| Parameter | In | Type | Required | Description |
| --- | --- | --- | --- | --- |
| `network` | query | string: `mainnet`, `testnet` | no | `mainnet` or `testnet`. Required, exactly once, when the server was started with more than one database; a single-network server also accepts its own name. |

| Status | Meaning | Body |
| --- | --- | --- |
| 200 | Adoption statistics | `Stats` |
| 400 | Invalid parameter or cursor | `Error` |
| 429 | `serve --rate-limit` is set and this client IP used its per-minute budget | `Error`; header `Retry-After` |
| 500 | Internal server error | `Error` |

### `GET /v1/stats/toolchains`

Toolchain versions of the measured code, with declaration and SEP-41 match rates.

Buckets the measured code (the same population as `adoption` in `/v1/stats`) by the
`rsver`, `rssdkver` and `cliver` meta values the Soroban toolchain writes, counting
unique Wasm hashes and live contracts side by side. Takes only `network`.

| Parameter | In | Type | Required | Description |
| --- | --- | --- | --- | --- |
| `network` | query | string: `mainnet`, `testnet` | no | `mainnet` or `testnet`. Required, exactly once, when the server was started with more than one database; a single-network server also accepts its own name. |

| Status | Meaning | Body |
| --- | --- | --- |
| 200 | Toolchain distribution | `ToolchainStats` |
| 400 | Invalid parameter or cursor | `Error` |
| 429 | `serve --rate-limit` is set and this client IP used its per-minute budget | `Error`; header `Retry-After` |
| 500 | Internal server error | `Error` |

### `GET /v1/stats/history`

Adoption trend recorded by phase0, one series per census method.

Serves the adoption trend `sep47idx phase0` recorded for the network: each run's
declaration rates and per-SEP declared and inferred counts, with the method, parser
version and ruleset versions it was measured with. Runs with different methods are in
different series, so they are never compared in one table. The points come from the
Phase 0 report committed with the server's build: `report/<network>-trend.json`, or
`report/<network>-summary.json` as a single point when no run has written the trend file yet.
`source` names the file. It does not read the index. The response has no `ETag`,
because a new build can change it at the same index position. Takes only `network`.

| Parameter | In | Type | Required | Description |
| --- | --- | --- | --- | --- |
| `network` | query | string: `mainnet`, `testnet` | no | `mainnet` or `testnet`. Required, exactly once, when the server was started with more than one database; a single-network server also accepts its own name. |

| Status | Meaning | Body |
| --- | --- | --- |
| 200 | Adoption history; `series` is empty and `source` null when the report holds no run for the network | `StatsHistory` |
| 400 | Invalid parameter or cursor | `Error` |
| 429 | `serve --rate-limit` is set and this client IP used its per-minute budget | `Error`; header `Retry-After` |
| 500 | Internal server error | `Error` |

### `GET /v1/rules`

The rule files this server loaded and matches against.

One entry per rule file in SEP order: the `ruleset_version` that inferred results
name, where the rules came from, the SHA-256 of the file's bytes (the value sync
stores with every match), how many required and optional functions it lists, and
the older versions of the SEP shipped with it, newest first. The list is fixed
when the server starts. Takes only `network`.

| Parameter | In | Type | Required | Description |
| --- | --- | --- | --- | --- |
| `network` | query | string: `mainnet`, `testnet` | no | `mainnet` or `testnet`. Required, exactly once, when the server was started with more than one database; a single-network server also accepts its own name. |

| Status | Meaning | Body |
| --- | --- | --- |
| 200 | Loaded rule files | `Rules` |
| 400 | Invalid parameter or cursor | `Error` |
| 429 | `serve --rate-limit` is set and this client IP used its per-minute budget | `Error`; header `Retry-After` |
| 500 | Internal server error | `Error` |

### `GET /v1/health`

Network, last indexed ledger, fresh RPC tip, and sync lag.

Reads the stored last ledger and asks the RPC for its tip on every request.
`status: ok` means both could be read; it does not assert a lag target.
Takes only `network`.

| Parameter | In | Type | Required | Description |
| --- | --- | --- | --- | --- |
| `network` | query | string: `mainnet`, `testnet` | no | `mainnet` or `testnet`. Required, exactly once, when the server was started with more than one database; a single-network server also accepts its own name. |

| Status | Meaning | Body |
| --- | --- | --- |
| 200 | Health record | `Health` |
| 400 | Invalid parameter or cursor | `Error` |
| 429 | `serve --rate-limit` is set and this client IP used its per-minute budget | `Error`; header `Retry-After` |
| 500 | Internal server error | `Error` |
| 503 | The RPC tip cannot be read, or is behind the index | `Error` |

### `GET /v1/events/upgrades`

Server-Sent Events stream of contract version upgrades.

Each event has `id` set to its ledger and `data` set to a `VersionChange` as JSON.
Resume with `since` or the `Last-Event-ID` header; the header takes precedence.
`contract` and `sep` narrow the stream and combine with AND. They are validated
before the stream starts, like every other query parameter, and apply to a
resumed stream exactly as to a new one. Events of one ledger are never split
across reads, so resuming after the last `id` received loses nothing.
Connection limits and idle timeouts follow the server's settings. The server caps
the open streams in total (`--max-streams`, default 1000) and per peer IP
(`--max-streams-per-ip`, default 20); a request over a cap gets 429 `rate_limited`
with `Retry-After: 5`. On shutdown every open stream ends.

| Parameter | In | Type | Required | Description |
| --- | --- | --- | --- | --- |
| `since` | query | integer; 0 to 4294967295 | no | Replay upgrades from after this ledger |
| `contract` | query | string | no | Comma-separated contract IDs (full C… strkeys), at most 100; only upgrades of these contracts. |
| `sep` | query | string; example `41` | no | Comma-separated SEP numbers; only upgrades that change, for at least one of them, whether the code declares the SEP or the code's inferred status under the server's loaded ruleset. A contract's first version counts as a change from no code. |
| `Last-Event-ID` | header | string | no | The last event `id` received; resumes after that ledger and takes precedence over `since` |
| `network` | query | string: `mainnet`, `testnet` | no | `mainnet` or `testnet`. Required, exactly once, when the server was started with more than one database; a single-network server also accepts its own name. |

| Status | Meaning | Body |
| --- | --- | --- |
| 200 | Event stream | `VersionChange` events (`text/event-stream`) |
| 400 | Invalid parameter or cursor | `Error` |
| 429 | `serve --rate-limit` is set and this client IP used its per-minute budget | `Error`; header `Retry-After` |
| 500 | Internal server error | `Error` |

### Response schemas

Fields marked required are always present; an optional field may be absent. A type ending in "or null" is present with a null value when there is nothing to report.

#### `ContractSummary`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `contract_id` | string | yes | C… strkey |
| `kind` | string: `wasm`, `wasm_ref`, `sac` | yes |  |
| `wasm_hash` | string or null | yes | 64 lowercase hex characters; null for SAC or unresolved wasm_ref |
| `exec_ref` | `ExecRef` or null | yes | CAP-85 executable reference; null unless kind is wasm_ref |
| `archived` | boolean | yes |  |

#### `ExecRef`

CAP-85 executable reference; null unless kind is wasm_ref

Type: object or null.

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `owner` | string | yes |  |
| `tag` | string | yes |  |

#### `ContractPage`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `contracts` | array of `ContractSummary` | yes |  |
| `next_cursor` | string or null | yes | Opaque cursor for the next page; null on the last |
| `parser_version` | string | yes |  |
| `tier` | string: `declared`, `inferred`, `verified`, `protocol` | yes |  |
| `ruleset_versions` | object of string | no | Present when tier is `inferred`; maps SEP number to ruleset version |

#### `ContractLookup`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `contracts` | array of `ContractSummary` | yes | Found contracts in request order, archived ones included with `archived` true |
| `not_found` | array of string | yes | Every requested ID the index does not know |
| `parser_version` | string | yes |  |
| `as_of_ledger` | integer (int64) | yes |  |

#### `Signature`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `inputs` | array of string | yes | Canonical input type names, in order |
| `outputs` | array of string | yes | Canonical output type names |

#### `Mismatch`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `fn` | string | yes |  |
| `reason` | string: `types`, `duplicate` | yes | `types`: present with other types; `duplicate`: present more than once |
| `optional` | boolean | no | Present and true only for an optional function |
| `expected` | `Signature` | yes |  |
| `actual` | `Signature` | yes |  |

#### `InferredDetail`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `status` | string: `match`, `partial`, `mismatch`, `no_spec` | yes |  |
| `ruleset_version` | string | yes |  |
| `missing` | array of string | yes |  |
| `mismatched` | array of `Mismatch` | yes |  |
| `matched_version` | string or null | yes | Newest ruleset version of the SEP this interface matches in full; null when none does |

#### `VerificationDetail`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `verdict` | string: `pass`, `fail`, `unverifiable` | yes |  |
| `tool` | string | yes |  |
| `tool_version` | string | yes |  |
| `run_at` | string (date-time) | yes |  |
| `stale` | boolean | yes |  |

#### `ClaimDetail`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `sep` | integer | yes |  |
| `declared` | boolean | yes |  |
| `inferred` | `InferredDetail` or null | yes |  |
| `verified` | `VerificationDetail` or null | yes | null when no verification has run; stale when the Wasm changed since |
| `protocol` | boolean | yes |  |
| `source` | string | yes |  |
| `anomaly` | string or null | yes |  |

#### `VersionSummary`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `wasm_hash` | string or null | yes |  |
| `from_ledger` | integer (int64) | yes |  |
| `to_ledger` | integer (int64) or null | yes | null while this version is current |
| `exec_ref` | `ExecRef` or null | yes | CAP-85 executable reference; null unless kind is wasm_ref |
| `created_tx_hash` | string | no | Transaction that created the contract, when recorded |
| `created_source_account` | string | no | Source account of that transaction, when recorded |

#### `ContractDetail`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `contract_id` | string | yes |  |
| `network` | string | yes |  |
| `kind` | string: `wasm`, `wasm_ref`, `sac` | yes |  |
| `wasm_hash` | string or null | yes |  |
| `exec_ref` | `ExecRef` or null | yes | CAP-85 executable reference; null unless kind is wasm_ref |
| `archived` | boolean | yes |  |
| `claims` | array of `ClaimDetail` | yes |  |
| `history` | array of `VersionSummary` | yes |  |
| `parser_version` | string | yes |  |
| `as_of_ledger` | integer (int64) | yes |  |

#### `HistoryVersion`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `wasm_hash` | string or null | yes |  |
| `from_ledger` | integer (int64) | yes |  |
| `to_ledger` | integer (int64) or null | yes | null while this version is current |
| `exec_ref` | `ExecRef` or null | yes | CAP-85 executable reference; null unless kind is wasm_ref |
| `created_tx_hash` | string | no | Transaction that created the contract, when recorded |
| `created_source_account` | string | no | Source account of that transaction, when recorded |
| `claims` | array of `ClaimDetail` | yes |  |
| `changes` | `Changes` | no | SEPs gained or lost in each tier compared with the previous version; absent for the first version |

#### `Changes`

SEPs gained or lost in each tier compared with the previous version; absent for the first version

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `declared` | `TierChanges` | no | SEPs that appeared or disappeared in one tier |
| `inferred` | `TierChanges` | no | SEPs that appeared or disappeared in one tier |
| `protocol` | `TierChanges` | no | SEPs that appeared or disappeared in one tier |

#### `TierChanges`

SEPs that appeared or disappeared in one tier

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `gained` | array of integer | yes |  |
| `lost` | array of integer | yes |  |

#### `HistoryDetail`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `contract_id` | string | yes |  |
| `network` | string | yes |  |
| `history` | array of `HistoryVersion` | yes |  |
| `parser_version` | string | yes |  |
| `as_of_ledger` | integer (int64) | yes |  |
| `next_cursor` | string or null | yes |  |

#### `Coverage`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `required_ok` | integer | yes |  |
| `optional_ok` | integer | yes |  |
| `extra` | integer | yes |  |

#### `InterfaceMatch`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `sep` | integer | yes |  |
| `ruleset_version` | string | yes |  |
| `status` | string: `match`, `partial`, `mismatch`, `no_spec` | yes |  |
| `ok_count` | integer | yes |  |
| `missing` | array of string | yes |  |
| `mismatched` | array of `Mismatch` | yes |  |
| `matched_variants` | object of string | yes |  |
| `extra` | array of string | no | Spec functions no rule mentions; present when the functions are stored |
| `coverage` | `Coverage` | no |  |
| `matched_version` | string or null | yes | Newest ruleset version this interface matches in full; null when none does |

#### `MetaKV`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `key` | string | yes |  |
| `value` | string | yes |  |

#### `WasmClaim`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `sep` | integer | yes |  |
| `source` | string | yes |  |
| `raw_token` | string | yes |  |
| `anomaly` | string or null | yes |  |

#### `WasmAnomaly`

A token that produced no claim

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `raw_token` | string | yes |  |
| `anomaly` | string | yes |  |

#### `WasmDetail`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `wasm_hash` | string | yes |  |
| `meta` | array of `MetaKV` or null | yes | Every contractmetav0 entry; null when the Wasm has none recorded |
| `claims` | array of `WasmClaim` | yes |  |
| `anomalies` | array of `WasmAnomaly` | yes |  |
| `interface_matches` | array of `InterfaceMatch` | yes |  |
| `contracts` | array of `ContractSummary` | yes |  |
| `next_cursor` | string or null | yes |  |
| `parse_status` | string: `ok`, `partial`, `error`, `archived` | yes |  |
| `parse_error` | string or null | yes |  |
| `parser_version` | string | yes |  |
| `interface_version` | integer or null | yes | Protocol the code was built against, from contractenvmetav0; null when absent or unreadable |
| `interface_prerelease` | integer or null | yes | Pre-release number from contractenvmetav0; null when absent or unreadable |
| `as_of_ledger` | integer (int64) | yes |  |

#### `SepRow`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `sep` | integer | yes |  |
| `declared` | integer | yes |  |
| `inferred` | integer | yes |  |
| `verified` | integer | yes |  |
| `protocol` | integer | yes |  |

#### `SepPage`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `seps` | array of `SepRow` | yes |  |
| `next_cursor` | string or null | yes |  |
| `ruleset_versions` | object of string | yes |  |
| `parser_version` | string | yes |  |
| `as_of_ledger` | integer (int64) | yes |  |

#### `Adoption`

Adoption counters over measured contracts and used Wasm hashes; field names are served as written

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `LiveSAC` | integer | yes |  |
| `LiveWasm` | integer | yes |  |
| `LiveWasmRef` | integer | yes |  |
| `WasmRefUnresolved` | integer | yes |  |
| `MeasuredContracts` | integer | yes |  |
| `UsedHashes` | integer | yes |  |
| `DeclaringContracts` | integer | yes |  |
| `DeclaringUsedHashes` | integer | yes |  |
| `SEP41ByContract` | object of integer | yes | SEP-41 inferred status to measured contracts |
| `SEP41ByUsedHash` | object of integer | yes | SEP-41 inferred status to used Wasm hashes |
| `GapContracts` | integer | yes |  |
| `GapUsedHashes` | integer | yes |  |

#### `SACBreakdown`

Live Stellar Asset Contracts split by the asset each wraps, read from the asset name the protocol writes in each SAC's METADATA; native + issued + unknown equals adoption.LiveSAC

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `native` | integer | yes | Live SACs for the native asset |
| `issued` | integer | yes | Live SACs for issued assets (CODE:ISSUER) |
| `unknown` | integer | yes | Live SACs whose asset name the index did not record |
| `top_issuers` | array of `SACIssuer` | yes | Issuers ranked by live SACs, most first, ties by issuer; at most 10, empty when no issued SAC is live |

#### `SACIssuer`

One issuing account and its number of live SACs, one per asset code

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `issuer` | string | yes | Issuing account (G... strkey), as the SAC's asset name records it |
| `contracts` | integer | yes |  |

#### `Stats`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `network` | string | yes |  |
| `adoption` | `Adoption` | yes | Adoption counters over measured contracts and used Wasm hashes; field names are served as written |
| `sac` | `SACBreakdown` | yes | Live Stellar Asset Contracts split by the asset each wraps, read from the asset name the protocol writes in each SAC's METADATA; native + issued + unknown equals adoption.LiveSAC |
| `anomalies` | object of integer | yes | Anomaly token counts keyed by anomaly code |
| `archived_contracts` | integer | yes |  |
| `total_contracts` | integer | yes |  |
| `last_ledger` | integer (int64) | yes |  |
| `last_protocol` | integer or null | yes | Protocol version `last_ledger` closed under; null before the first sync batch records one |
| `ruleset_versions` | object of string | yes |  |
| `parser_version` | string | yes |  |
| `queued_wasm_fetches` | integer | yes | Wasm fetches waiting to be retried |
| `oldest_queued_wasm_ledger` | integer (int64) or null | yes | Lowest first-failure ledger among queued Wasm fetches; null when the queue is empty or any queued entry has an unknown originating ledger |

#### `ToolchainStats`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `network` | string | yes |  |
| `measured_hashes` | integer | yes |  |
| `measured_contracts` | integer | yes |  |
| `toolchains` | object of array of `ToolchainBucket` | yes | Buckets keyed by meta key (`rsver`, `rssdkver`, `cliver`) |
| `sep41_ruleset_version` | string or null | yes | SEP-41 rule file the match counts use; null when none is loaded |
| `parser_version` | string | yes |  |
| `as_of_ledger` | integer (int64) | yes |  |

#### `ToolchainBucket`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `version` | string | yes | Value as written, including any `#commit` suffix; `unknown` or `multiple` when there is no single usable value |
| `hashes` | integer | yes |  |
| `contracts` | integer | yes |  |
| `declaring_hashes` | integer | yes |  |
| `declaring_contracts` | integer | yes |  |
| `sep41_match_hashes` | integer | yes |  |
| `sep41_match_contracts` | integer | yes |  |
| `declaring_pct_by_hash` | number | yes | Percentage of the bucket's hashes, rounded to two decimals |
| `declaring_pct_by_contract` | number | yes |  |
| `sep41_match_pct_by_hash` | number | yes |  |
| `sep41_match_pct_by_contract` | number | yes |  |

#### `StatsHistory`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `network` | string | yes |  |
| `source` | string or null | yes | Report file the points were read from, for example report/testnet-trend.json; null when the report holds no run for the network |
| `series` | array of `TrendSeries` | yes | One series per census method, in the order each method first ran |

#### `TrendSeries`

The runs that used one method, oldest first

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `method` | string | yes |  |
| `points` | array of `TrendPoint` | yes |  |

#### `TrendPoint`

One phase0 run, with the method, parser and ruleset versions it was measured with

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `generated_at` | string (date-time) | yes | UTC RFC 3339 time of the run |
| `latest_ledger` | integer (int64) | yes | Latest ledger when the run read the network |
| `method` | string | yes |  |
| `parser_version` | string | yes |  |
| `ruleset_versions` | array of string | yes |  |
| `declares_any_by_hash` | `TrendRate` | yes | n of the measured population declare a SEP; pct is 100 n / of |
| `declares_any_by_contract` | `TrendRate` | yes | n of the measured population declare a SEP; pct is 100 n / of |
| `per_sep` | array of `TrendSEP` | yes |  |

#### `TrendRate`

n of the measured population declare a SEP; pct is 100 n / of

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `n` | integer | yes |  |
| `of` | integer | yes |  |
| `pct` | number | yes |  |

#### `TrendSEP`

One SEP's counts at one run

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `sep` | integer | yes |  |
| `declared` | `TrendCount` | yes | Wasm hashes and contracts |
| `inferred` | `TrendCount` or null | yes | null when the run loaded no rule file for the SEP, so "not measured" never reads as zero |

#### `TrendCount`

Wasm hashes and contracts

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `hashes` | integer | yes |  |
| `contracts` | integer | yes |  |

#### `Rules`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `rules` | array of `RulesetInfo` | yes |  |

#### `RulesetInfo`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `sep` | integer | yes |  |
| `ruleset_version` | string | yes | The version inferred results report for this SEP |
| `source` | string | yes | Where the rules came from, as the rule file states it |
| `sha256` | string | yes | Lowercase hex SHA-256 of the rule file as loaded |
| `required_functions` | integer | yes |  |
| `optional_functions` | integer | yes |  |
| `history_versions` | array of string | yes | Older versions of this SEP shipped in rules/history, newest first; never the current version |

#### `Health`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `status` | string: `ok`, `initializing` | yes | `initializing` until the first ledger is indexed |
| `network` | string | yes |  |
| `last_ledger` | integer (int64) | yes |  |
| `latest_ledger` | integer (int64) | yes |  |
| `lag` | integer (int64) | yes |  |
| `last_protocol` | integer or null | yes | Protocol version `last_ledger` closed under; null before the first sync batch records one |

#### `VersionChange`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `contract_id` | string | yes |  |
| `previous_wasm_hash` | string or null | yes |  |
| `new_wasm_hash` | string or null | yes |  |
| `ledger` | integer (int64) | yes |  |
| `kind` | string: `wasm`, `wasm_ref`, `sac` | yes |  |
| `exec_ref` | `ExecRef` or null | yes | CAP-85 executable reference; null unless kind is wasm_ref |

#### `Networks`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `networks` | array of object | yes |  |

#### `Error`

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `error` | object | yes |  |

### Errors

Every error response has an `Error` body, `{"error":{"code":"...","message":"..."}}`. The `code` is one of `not_found`, `bad_request`, `rate_limited`, `internal`. Match on `code`; `message` is free text.

| Status | Meaning | Returned by |
| --- | --- | --- |
| 400 | Invalid parameter or cursor | every endpoint |
| 404 | Resource not found | `GET /v1/contracts/{id}`, `GET /v1/contracts/{id}/history`, `GET /v1/wasm/{hash}` |
| 429 | `serve --rate-limit` is set and this client IP used its per-minute budget | `GET /v1/contracts`, `GET /contracts`, `GET /v1/contracts/{id}`, `GET /v1/contracts/{id}/history`, `GET /v1/wasm/{hash}`, `GET /v1/seps`, `GET /v1/stats`, `GET /v1/stats/toolchains`, `GET /v1/stats/history`, `GET /v1/rules`, `GET /v1/health`, `GET /v1/events/upgrades` |
| 500 | Internal server error | every endpoint |
| 503 | The RPC tip cannot be read, or is behind the index | `GET /v1/health` |

<!-- END API reference -->

## Real testnet captures

Captured on 9 October 2026 from a real 200-contract retention-window sample,
seeded into `/workspace/scratch/stage-g/testnet.db`. This sample is not the full
network census. It has no declarations, so the declared query is honestly empty.
The seed is static: health lag grows until sync runs again. `status: ok` means
health could read the index and RPC tip; it does not assert a lag target.

The requests below were executed with curl against the local validation server.
This is a command reference, not a hosted deployment. JSON is formatted for reading.

### Declared contracts

```sh
curl --fail --silent --show-error 'http://127.0.0.1:8080/v1/contracts?implements=41'
```

```json
{
  "contracts": [],
  "next_cursor": null,
  "parser_version": "1",
  "tier": "declared"
}
```

### Inferred contracts

```sh
curl --fail --silent --show-error 'http://127.0.0.1:8080/v1/contracts?implements=41&tier=inferred&limit=1'
```

```json
{
  "contracts": [
    {
      "contract_id": "CAEWTQQW3RGKV67IK2K64BNXRFUYTPNIDKSTGZULV3E3JQMQQECTBRCR",
      "kind": "wasm",
      "wasm_hash": "7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5",
      "exec_ref": null,
      "archived": false
    }
  ],
  "next_cursor": "eyJ2IjoxLCJpZCI6IkNBRVdUUVFXM1JHS1Y2N0lLMks2NEJOWFJGVVlUUE5JREtTVEdaVUxWM0UzSlFNUVFFQ1RCUkNSIn0",
  "parser_version": "1",
  "tier": "inferred",
  "ruleset_versions": {
    "41": "sep41-v0.5.2"
  }
}
```

### Protocol contracts through the alias

```sh
curl --fail --silent --show-error 'http://127.0.0.1:8080/contracts?tier=protocol&limit=1'
```

```json
{
  "contracts": [
    {
      "contract_id": "CASK4VAA6RFSYXGD6HHQSKD3UBKRFHZL5DDWM3VXTCVTI27PRWTAFNQB",
      "kind": "sac",
      "wasm_hash": null,
      "exec_ref": null,
      "archived": false
    }
  ],
  "next_cursor": "eyJ2IjoxLCJpZCI6IkNBU0s0VkFBNlJGU1lYR0Q2SEhRU0tEM1VCS1JGSFpMNUREV00zVlhUQ1ZUSTI3UFJXVEFGTlFCIn0",
  "parser_version": "1",
  "tier": "protocol"
}
```

### Contract detail

```sh
curl --fail --silent --show-error 'http://127.0.0.1:8080/v1/contracts/CAEWTQQW3RGKV67IK2K64BNXRFUYTPNIDKSTGZULV3E3JQMQQECTBRCR'
```

```json
{
  "contract_id": "CAEWTQQW3RGKV67IK2K64BNXRFUYTPNIDKSTGZULV3E3JQMQQECTBRCR",
  "network": "testnet",
  "kind": "wasm",
  "wasm_hash": "7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5",
  "exec_ref": null,
  "archived": false,
  "claims": [
    {
      "sep": 41,
      "declared": false,
      "inferred": {
        "status": "match",
        "ruleset_version": "sep41-v0.5.2",
        "missing": [],
        "mismatched": []
      },
      "verified": null,
      "protocol": false,
      "source": "interface-match",
      "anomaly": null
    }
  ],
  "history": [
    {
      "wasm_hash": "7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5",
      "from_ledger": 5067557,
      "to_ledger": null,
      "exec_ref": null
    }
  ],
  "parser_version": "1",
  "as_of_ledger": 5097816
}
```

### Version history

```sh
curl --fail --silent --show-error 'http://127.0.0.1:8080/v1/contracts/CAEWTQQW3RGKV67IK2K64BNXRFUYTPNIDKSTGZULV3E3JQMQQECTBRCR/history'
```

```json
{
  "contract_id": "CAEWTQQW3RGKV67IK2K64BNXRFUYTPNIDKSTGZULV3E3JQMQQECTBRCR",
  "network": "testnet",
  "history": [
    {
      "wasm_hash": "7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5",
      "from_ledger": 5067557,
      "to_ledger": null,
      "exec_ref": null,
      "claims": [
        {
          "sep": 41,
          "declared": false,
          "inferred": {
            "status": "match",
            "ruleset_version": "sep41-v0.5.2",
            "missing": [],
            "mismatched": []
          },
          "verified": null,
          "protocol": false,
          "source": "interface-match",
          "anomaly": null
        }
      ]
    }
  ],
  "parser_version": "1",
  "as_of_ledger": 5097816,
  "next_cursor": null
}
```

### Wasm evidence

```sh
curl --fail --silent --show-error 'http://127.0.0.1:8080/v1/wasm/7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5'
```

```json
{
  "wasm_hash": "7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5",
  "meta": [
    {
      "key": "rsver",
      "value": "1.97.1"
    },
    {
      "key": "rssdkver",
      "value": "26.1.0#175aa41306f383057a8cdfc84b68d931664fc34e"
    },
    {
      "key": "cliver",
      "value": "27.0.0#5a7c5fe76530bf4248477ac812fc757146b98cc4"
    }
  ],
  "claims": [],
  "anomalies": [],
  "interface_matches": [
    {
      "sep": 41,
      "ruleset_version": "sep41-v0.5.2",
      "status": "match",
      "ok_count": 10,
      "missing": [],
      "mismatched": [],
      "matched_variants": {
        "transfer.inputs[1]": "Address"
      }
    }
  ],
  "contracts": [
    {
      "contract_id": "CAEWTQQW3RGKV67IK2K64BNXRFUYTPNIDKSTGZULV3E3JQMQQECTBRCR",
      "kind": "wasm",
      "wasm_hash": "7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5",
      "exec_ref": null,
      "archived": false
    },
    {
      "contract_id": "CC6DOVVZ3XMBCNBWBOHELZNB2MJ5MLV4363DORZSDBQFH73CJD4VDWF2",
      "kind": "wasm",
      "wasm_hash": "7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5",
      "exec_ref": null,
      "archived": false
    },
    {
      "contract_id": "CCBMBHKOCWWHPR5WMOIFZJL3HJAIFFKHEXA4RMV5AZSTXDGR7IIAAKMF",
      "kind": "wasm",
      "wasm_hash": "7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5",
      "exec_ref": null,
      "archived": false
    },
    {
      "contract_id": "CCLDBPNWLEKX36LQ6G4M7IRXTOVTXXKIVASD34BP2ZWOJK5UM2NLEN3S",
      "kind": "wasm",
      "wasm_hash": "7494c2bb5e9f6dd3f831b078400746b86f748a65cf14f593b1adb3572e2feea5",
      "exec_ref": null,
      "archived": false
    }
  ],
  "next_cursor": null,
  "parse_status": "ok",
  "parse_error": null,
  "parser_version": "1",
  "as_of_ledger": 5097816
}
```

### SEP counts

```sh
curl --fail --silent --show-error 'http://127.0.0.1:8080/v1/seps'
```

```json
{
  "seps": [
    {
      "sep": 41,
      "declared": 0,
      "inferred": 27,
      "verified": 0,
      "protocol": 6
    }
  ],
  "next_cursor": null,
  "ruleset_versions": {
    "41": "sep41-v0.5.2"
  },
  "parser_version": "1",
  "as_of_ledger": 5097816
}
```

### Stored statistics

```sh
curl --fail --silent --show-error 'http://127.0.0.1:8080/v1/stats'
```

```json
{
  "network": "testnet",
  "adoption": {
    "LiveSAC": 6,
    "LiveWasm": 185,
    "LiveWasmRef": 0,
    "WasmRefUnresolved": 0,
    "MeasuredContracts": 183,
    "UsedHashes": 107,
    "DeclaringContracts": 0,
    "DeclaringUsedHashes": 0,
    "SEP41ByContract": {
      "match": 27,
      "mismatch": 138,
      "partial": 18
    },
    "SEP41ByUsedHash": {
      "match": 7,
      "mismatch": 98,
      "partial": 2
    },
    "GapContracts": 27,
    "GapUsedHashes": 7
  },
  "anomalies": {},
  "archived_contracts": 9,
  "total_contracts": 200,
  "last_ledger": 5097816,
  "ruleset_versions": {
    "41": "sep41-v0.5.2"
  },
  "parser_version": "1"
}
```

### Live health

This capture predates `last_protocol` (issue #80). A current build adds that
field after `lag`.

```sh
curl --fail --silent --show-error 'http://127.0.0.1:8080/v1/health'
```

```json
{
  "status": "ok",
  "network": "testnet",
  "last_ledger": 5097816,
  "latest_ledger": 5097914,
  "lag": 98
}
```

### Continue an inferred page

```sh
curl --fail --silent --show-error 'http://127.0.0.1:8080/v1/contracts?implements=41&tier=inferred&limit=1&cursor=eyJ2IjoxLCJpZCI6IkNBRVdUUVFXM1JHS1Y2N0lLMks2NEJOWFJGVVlUUE5JREtTVEdaVUxWM0UzSlFNUVFFQ1RCUkNSIn0'
```

```json
{
  "contracts": [
    {
      "contract_id": "CAEXK2QQJYJLQPWZKWEPJMHL73VD5PPLJVKC6WMJL3W5YMDQ2EKNMJZJ",
      "kind": "wasm",
      "wasm_hash": "a5f6b06ca8fb10a7f3d12ba5fae3361f04a242054757080cf14c375b88e1c898",
      "exec_ref": null,
      "archived": false
    }
  ],
  "next_cursor": "eyJ2IjoxLCJpZCI6IkNBRVhLMlFRSllKTFFQV1pLV0VQSk1ITDczVkQ1UFBMSlZLQzZXTUpMM1c1WU1EUTJFS05NSlpKIn0",
  "parser_version": "1",
  "tier": "inferred",
  "ruleset_versions": {
    "41": "sep41-v0.5.2"
  }
}
```

## Fixture snapshots

Every endpoint has a golden response snapshot in
`internal/api/testdata/snapshots/`. The test builds a fixture index through the
real ingest path. It applies the two recorded testnet ledgers 5062907 and
5062908, then two synthetic ledgers that create the golden Wasm fixtures, a
Stellar Asset Contract, a CAP-85 reference and an unresolved reference, and
upgrade one contract from `token_full_sep.wasm` to `token_partial.wasm`. The
RPC stub holds no entries, so code that only the recorded ledgers reference is
archived. Timestamps are replaced with `"<rfc3339>"`. `go test ./internal/api`
fails when a response drifts from its snapshot. Run
`go test ./internal/api -run Snapshot -update` to accept a reviewed change.

The examples below are generated from those snapshots, and the same test fails
if they differ. They show fixture data, not the live network.

<!-- BEGIN fixture snapshots: generated by `go test ./internal/api -run Snapshot -update`; do not edit by hand -->

### Contracts declaring SEP-41

```text
GET /v1/contracts?implements=41
```

```json
{
  "contracts": [
    {
      "contract_id": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAACHTU",
      "kind": "wasm",
      "wasm_hash": "1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96",
      "exec_ref": null,
      "archived": false
    },
    {
      "contract_id": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAGXCU",
      "kind": "wasm",
      "wasm_hash": "c51a97e72bb1d51aeebd9c60bfb174fb053a3a76292b9a779707713049eb000c",
      "exec_ref": null,
      "archived": false
    },
    {
      "contract_id": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAJOZE",
      "kind": "wasm",
      "wasm_hash": "82e05acf3bcb83adbc7ca8841fae5f7f412fd0cab61aa84015f94da9dc3fb54d",
      "exec_ref": null,
      "archived": false
    },
    {
      "contract_id": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAALGRU",
      "kind": "wasm",
      "wasm_hash": "2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880",
      "exec_ref": null,
      "archived": false
    },
    {
      "contract_id": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAPWAU",
      "kind": "wasm_ref",
      "wasm_hash": "1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96",
      "exec_ref": {
        "owner": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAASFXV",
        "tag": "token-v1"
      },
      "archived": false
    }
  ],
  "next_cursor": null,
  "parser_version": "1",
  "tier": "declared"
}
```

### Contracts whose interface matches SEP-41

```text
GET /v1/contracts?implements=41&tier=inferred
```

```json
{
  "contracts": [
    {
      "contract_id": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAACHTU",
      "kind": "wasm",
      "wasm_hash": "1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96",
      "exec_ref": null,
      "archived": false
    },
    {
      "contract_id": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAE7KE",
      "kind": "wasm",
      "wasm_hash": "b9dee7a76d341dcbc318157673752274f908e290e41735ba8c1305a522e5bcc5",
      "exec_ref": null,
      "archived": false
    },
    {
      "contract_id": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAPWAU",
      "kind": "wasm_ref",
      "wasm_hash": "1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96",
      "exec_ref": {
        "owner": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAASFXV",
        "tag": "token-v1"
      },
      "archived": false
    }
  ],
  "next_cursor": null,
  "parser_version": "1",
  "tier": "inferred",
  "ruleset_versions": {
    "40": "sep40-v0.1.0",
    "41": "sep41-v0.5.2",
    "44": "sep44-v0.2.1",
    "50": "sep50-v0.2.0",
    "56": "sep56-v0.1.2-r1",
    "61": "sep61-v0.0.1"
  }
}
```

### Bulk lookup

```text
GET /v1/contracts?ids=CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAACHTU,CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAN6IE,CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAPWAU,CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAQN7F,CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAALGRU,CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAGH6RY
```

```json
{
  "contracts": [
    {
      "contract_id": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAACHTU",
      "kind": "wasm",
      "wasm_hash": "1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96",
      "exec_ref": null,
      "archived": false
    },
    {
      "contract_id": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAN6IE",
      "kind": "sac",
      "wasm_hash": null,
      "exec_ref": null,
      "archived": false
    },
    {
      "contract_id": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAPWAU",
      "kind": "wasm_ref",
      "wasm_hash": "1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96",
      "exec_ref": {
        "owner": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAASFXV",
        "tag": "token-v1"
      },
      "archived": false
    },
    {
      "contract_id": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAQN7F",
      "kind": "wasm_ref",
      "wasm_hash": null,
      "exec_ref": {
        "owner": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAASFXV",
        "tag": "never-defined"
      },
      "archived": true
    },
    {
      "contract_id": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAALGRU",
      "kind": "wasm",
      "wasm_hash": "2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880",
      "exec_ref": null,
      "archived": false
    }
  ],
  "not_found": [
    "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAGH6RY"
  ],
  "parser_version": "1",
  "as_of_ledger": 5062910
}
```

### Declared and verified token

```text
GET /v1/contracts/CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAACHTU
```

```json
{
  "contract_id": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAACHTU",
  "network": "testnet",
  "kind": "wasm",
  "wasm_hash": "1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96",
  "exec_ref": null,
  "archived": false,
  "claims": [
    {
      "sep": 40,
      "declared": false,
      "inferred": {
        "status": "mismatch",
        "ruleset_version": "sep40-v0.1.0",
        "missing": [
          "assets",
          "base",
          "lastprice",
          "price",
          "prices",
          "resolution"
        ],
        "mismatched": [],
        "matched_version": null
      },
      "verified": null,
      "protocol": false,
      "source": "interface-match",
      "anomaly": null
    },
    {
      "sep": 41,
      "declared": true,
      "inferred": {
        "status": "match",
        "ruleset_version": "sep41-v0.5.2",
        "missing": [],
        "mismatched": [],
        "matched_version": "sep41-v0.5.2"
      },
      "verified": {
        "verdict": "pass",
        "tool": "soroban-guard",
        "tool_version": "0.0.0-fixture",
        "run_at": "<rfc3339>",
        "stale": false
      },
      "protocol": false,
      "source": "sep47-meta",
      "anomaly": null
    },
    {
      "sep": 44,
      "declared": false,
      "inferred": {
        "status": "mismatch",
        "ruleset_version": "sep44-v0.2.1",
        "missing": [
          "sep-41",
          "transfer_memo"
        ],
        "mismatched": [],
        "matched_version": null
      },
      "verified": null,
      "protocol": false,
      "source": "interface-match",
      "anomaly": null
    },
    {
      "sep": 50,
      "declared": false,
      "inferred": {
        "status": "mismatch",
        "ruleset_version": "sep50-v0.2.0",
        "missing": [
          "approve_for_all",
          "get_approved",
          "is_approved_for_all",
          "owner_of",
          "token_uri"
        ],
        "mismatched": [
          {
            "fn": "approve",
            "reason": "types",
            "expected": {
              "inputs": [
                "Address",
                "Address",
                "u32",
                "u32"
              ],
              "outputs": []
            },
            "actual": {
              "inputs": [
                "Address",
                "Address",
                "i128",
                "u32"
              ],
              "outputs": []
            }
          },
          {
            "fn": "balance",
            "reason": "types",
            "expected": {
              "inputs": [
                "Address"
              ],
              "outputs": [
                "u64"
              ]
            },
            "actual": {
              "inputs": [
                "Address"
              ],
              "outputs": [
                "i128"
              ]
            }
          },
          {
            "fn": "transfer",
            "reason": "types",
            "expected": {
              "inputs": [
                "Address",
                "Address",
                "u32"
              ],
              "outputs": []
            },
            "actual": {
              "inputs": [
                "Address",
                "MuxedAddress",
                "i128"
              ],
              "outputs": []
            }
          },
          {
            "fn": "transfer_from",
            "reason": "types",
            "expected": {
              "inputs": [
                "Address",
                "Address",
                "Address",
                "u32"
              ],
              "outputs": []
            },
            "actual": {
              "inputs": [
                "Address",
                "Address",
                "Address",
                "i128"
              ],
              "outputs": []
            }
          }
        ],
        "matched_version": null
      },
      "verified": null,
      "protocol": false,
      "source": "interface-match",
      "anomaly": null
    },
    {
      "sep": 56,
      "declared": false,
      "inferred": {
        "status": "mismatch",
        "ruleset_version": "sep56-v0.1.2-r1",
        "missing": [
          "convert_to_assets",
          "convert_to_shares",
          "deposit",
          "max_deposit",
          "max_mint",
          "max_redeem",
          "max_withdraw",
          "preview_deposit",
          "preview_mint",
          "preview_redeem",
          "preview_withdraw",
          "query_asset",
          "redeem",
          "total_assets",
          "total_supply",
          "withdraw"
        ],
        "mismatched": [
          {
            "fn": "mint",
            "reason": "types",
            "expected": {
              "inputs": [
                "i128",
                "Address",
                "Address",
                "Address"
              ],
              "outputs": [
                "i128"
              ]
            },
            "actual": {
              "inputs": [
                "Address",
                "i128"
              ],
              "outputs": []
            }
          }
        ],
        "matched_version": null
      },
      "verified": null,
      "protocol": false,
      "source": "interface-match",
      "anomaly": null
    },
    {
      "sep": 61,
      "declared": false,
      "inferred": {
        "status": "mismatch",
        "ruleset_version": "sep61-v0.0.1",
        "missing": [
          "authorize_trustline",
          "is_authorized",
          "is_eligible"
        ],
        "mismatched": [],
        "matched_version": null
      },
      "verified": null,
      "protocol": false,
      "source": "interface-match",
      "anomaly": null
    }
  ],
  "history": [
    {
      "wasm_hash": "1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96",
      "from_ledger": 5062909,
      "to_ledger": null,
      "exec_ref": null
    }
  ],
  "parser_version": "1",
  "as_of_ledger": 5062910
}
```

### CAP-85 reference contract

```text
GET /v1/contracts/CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAPWAU
```

```json
{
  "contract_id": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAPWAU",
  "network": "testnet",
  "kind": "wasm_ref",
  "wasm_hash": "1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96",
  "exec_ref": {
    "owner": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAASFXV",
    "tag": "token-v1"
  },
  "archived": false,
  "claims": [
    {
      "sep": 40,
      "declared": false,
      "inferred": {
        "status": "mismatch",
        "ruleset_version": "sep40-v0.1.0",
        "missing": [
          "assets",
          "base",
          "lastprice",
          "price",
          "prices",
          "resolution"
        ],
        "mismatched": [],
        "matched_version": null
      },
      "verified": null,
      "protocol": false,
      "source": "interface-match",
      "anomaly": null
    },
    {
      "sep": 41,
      "declared": true,
      "inferred": {
        "status": "match",
        "ruleset_version": "sep41-v0.5.2",
        "missing": [],
        "mismatched": [],
        "matched_version": "sep41-v0.5.2"
      },
      "verified": null,
      "protocol": false,
      "source": "sep47-meta",
      "anomaly": null
    },
    {
      "sep": 44,
      "declared": false,
      "inferred": {
        "status": "mismatch",
        "ruleset_version": "sep44-v0.2.1",
        "missing": [
          "sep-41",
          "transfer_memo"
        ],
        "mismatched": [],
        "matched_version": null
      },
      "verified": null,
      "protocol": false,
      "source": "interface-match",
      "anomaly": null
    },
    {
      "sep": 50,
      "declared": false,
      "inferred": {
        "status": "mismatch",
        "ruleset_version": "sep50-v0.2.0",
        "missing": [
          "approve_for_all",
          "get_approved",
          "is_approved_for_all",
          "owner_of",
          "token_uri"
        ],
        "mismatched": [
          {
            "fn": "approve",
            "reason": "types",
            "expected": {
              "inputs": [
                "Address",
                "Address",
                "u32",
                "u32"
              ],
              "outputs": []
            },
            "actual": {
              "inputs": [
                "Address",
                "Address",
                "i128",
                "u32"
              ],
              "outputs": []
            }
          },
          {
            "fn": "balance",
            "reason": "types",
            "expected": {
              "inputs": [
                "Address"
              ],
              "outputs": [
                "u64"
              ]
            },
            "actual": {
              "inputs": [
                "Address"
              ],
              "outputs": [
                "i128"
              ]
            }
          },
          {
            "fn": "transfer",
            "reason": "types",
            "expected": {
              "inputs": [
                "Address",
                "Address",
                "u32"
              ],
              "outputs": []
            },
            "actual": {
              "inputs": [
                "Address",
                "MuxedAddress",
                "i128"
              ],
              "outputs": []
            }
          },
          {
            "fn": "transfer_from",
            "reason": "types",
            "expected": {
              "inputs": [
                "Address",
                "Address",
                "Address",
                "u32"
              ],
              "outputs": []
            },
            "actual": {
              "inputs": [
                "Address",
                "Address",
                "Address",
                "i128"
              ],
              "outputs": []
            }
          }
        ],
        "matched_version": null
      },
      "verified": null,
      "protocol": false,
      "source": "interface-match",
      "anomaly": null
    },
    {
      "sep": 56,
      "declared": false,
      "inferred": {
        "status": "mismatch",
        "ruleset_version": "sep56-v0.1.2-r1",
        "missing": [
          "convert_to_assets",
          "convert_to_shares",
          "deposit",
          "max_deposit",
          "max_mint",
          "max_redeem",
          "max_withdraw",
          "preview_deposit",
          "preview_mint",
          "preview_redeem",
          "preview_withdraw",
          "query_asset",
          "redeem",
          "total_assets",
          "total_supply",
          "withdraw"
        ],
        "mismatched": [
          {
            "fn": "mint",
            "reason": "types",
            "expected": {
              "inputs": [
                "i128",
                "Address",
                "Address",
                "Address"
              ],
              "outputs": [
                "i128"
              ]
            },
            "actual": {
              "inputs": [
                "Address",
                "i128"
              ],
              "outputs": []
            }
          }
        ],
        "matched_version": null
      },
      "verified": null,
      "protocol": false,
      "source": "interface-match",
      "anomaly": null
    },
    {
      "sep": 61,
      "declared": false,
      "inferred": {
        "status": "mismatch",
        "ruleset_version": "sep61-v0.0.1",
        "missing": [
          "authorize_trustline",
          "is_authorized",
          "is_eligible"
        ],
        "mismatched": [],
        "matched_version": null
      },
      "verified": null,
      "protocol": false,
      "source": "interface-match",
      "anomaly": null
    }
  ],
  "history": [
    {
      "wasm_hash": "1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96",
      "from_ledger": 5062909,
      "to_ledger": null,
      "exec_ref": {
        "owner": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAASFXV",
        "tag": "token-v1"
      }
    }
  ],
  "parser_version": "1",
  "as_of_ledger": 5062910
}
```

### Upgraded contract history

```text
GET /v1/contracts/CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAALGRU/history
```

```json
{
  "contract_id": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAALGRU",
  "network": "testnet",
  "history": [
    {
      "wasm_hash": "1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96",
      "from_ledger": 5062909,
      "to_ledger": 5062910,
      "exec_ref": null,
      "claims": [
        {
          "sep": 40,
          "declared": false,
          "inferred": {
            "status": "mismatch",
            "ruleset_version": "sep40-v0.1.0",
            "missing": [
              "assets",
              "base",
              "lastprice",
              "price",
              "prices",
              "resolution"
            ],
            "mismatched": [],
            "matched_version": null
          },
          "verified": null,
          "protocol": false,
          "source": "interface-match",
          "anomaly": null
        },
        {
          "sep": 41,
          "declared": true,
          "inferred": {
            "status": "match",
            "ruleset_version": "sep41-v0.5.2",
            "missing": [],
            "mismatched": [],
            "matched_version": null
          },
          "verified": {
            "verdict": "pass",
            "tool": "soroban-guard",
            "tool_version": "0.0.0-fixture",
            "run_at": "<rfc3339>",
            "stale": true
          },
          "protocol": false,
          "source": "sep47-meta",
          "anomaly": null
        },
        {
          "sep": 44,
          "declared": false,
          "inferred": {
            "status": "mismatch",
            "ruleset_version": "sep44-v0.2.1",
            "missing": [
              "sep-41",
              "transfer_memo"
            ],
            "mismatched": [],
            "matched_version": null
          },
          "verified": null,
          "protocol": false,
          "source": "interface-match",
          "anomaly": null
        },
        {
          "sep": 50,
          "declared": false,
          "inferred": {
            "status": "mismatch",
            "ruleset_version": "sep50-v0.2.0",
            "missing": [
              "approve_for_all",
              "get_approved",
              "is_approved_for_all",
              "owner_of",
              "token_uri"
            ],
            "mismatched": [
              {
                "fn": "approve",
                "reason": "types",
                "expected": {
                  "inputs": [
                    "Address",
                    "Address",
                    "u32",
                    "u32"
                  ],
                  "outputs": []
                },
                "actual": {
                  "inputs": [
                    "Address",
                    "Address",
                    "i128",
                    "u32"
                  ],
                  "outputs": []
                }
              },
              {
                "fn": "balance",
                "reason": "types",
                "expected": {
                  "inputs": [
                    "Address"
                  ],
                  "outputs": [
                    "u64"
                  ]
                },
                "actual": {
                  "inputs": [
                    "Address"
                  ],
                  "outputs": [
                    "i128"
                  ]
                }
              },
              {
                "fn": "transfer",
                "reason": "types",
                "expected": {
                  "inputs": [
                    "Address",
                    "Address",
                    "u32"
                  ],
                  "outputs": []
                },
                "actual": {
                  "inputs": [
                    "Address",
                    "MuxedAddress",
                    "i128"
                  ],
                  "outputs": []
                }
              },
              {
                "fn": "transfer_from",
                "reason": "types",
                "expected": {
                  "inputs": [
                    "Address",
                    "Address",
                    "Address",
                    "u32"
                  ],
                  "outputs": []
                },
                "actual": {
                  "inputs": [
                    "Address",
                    "Address",
                    "Address",
                    "i128"
                  ],
                  "outputs": []
                }
              }
            ],
            "matched_version": null
          },
          "verified": null,
          "protocol": false,
          "source": "interface-match",
          "anomaly": null
        },
        {
          "sep": 56,
          "declared": false,
          "inferred": {
            "status": "mismatch",
            "ruleset_version": "sep56-v0.1.2-r1",
            "missing": [
              "convert_to_assets",
              "convert_to_shares",
              "deposit",
              "max_deposit",
              "max_mint",
              "max_redeem",
              "max_withdraw",
              "preview_deposit",
              "preview_mint",
              "preview_redeem",
              "preview_withdraw",
              "query_asset",
              "redeem",
              "total_assets",
              "total_supply",
              "withdraw"
            ],
            "mismatched": [
              {
                "fn": "mint",
                "reason": "types",
                "expected": {
                  "inputs": [
                    "i128",
                    "Address",
                    "Address",
                    "Address"
                  ],
                  "outputs": [
                    "i128"
                  ]
                },
                "actual": {
                  "inputs": [
                    "Address",
                    "i128"
                  ],
                  "outputs": []
                }
              }
            ],
            "matched_version": null
          },
          "verified": null,
          "protocol": false,
          "source": "interface-match",
          "anomaly": null
        },
        {
          "sep": 61,
          "declared": false,
          "inferred": {
            "status": "mismatch",
            "ruleset_version": "sep61-v0.0.1",
            "missing": [
              "authorize_trustline",
              "is_authorized",
              "is_eligible"
            ],
            "mismatched": [],
            "matched_version": null
          },
          "verified": null,
          "protocol": false,
          "source": "interface-match",
          "anomaly": null
        }
      ]
    },
    {
      "wasm_hash": "2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880",
      "from_ledger": 5062910,
      "to_ledger": null,
      "exec_ref": null,
      "claims": [
        {
          "sep": 40,
          "declared": false,
          "inferred": {
            "status": "mismatch",
            "ruleset_version": "sep40-v0.1.0",
            "missing": [
              "assets",
              "base",
              "lastprice",
              "price",
              "prices",
              "resolution"
            ],
            "mismatched": [],
            "matched_version": null
          },
          "verified": null,
          "protocol": false,
          "source": "interface-match",
          "anomaly": null
        },
        {
          "sep": 41,
          "declared": true,
          "inferred": {
            "status": "partial",
            "ruleset_version": "sep41-v0.5.2",
            "missing": [
              "burn",
              "burn_from"
            ],
            "mismatched": [],
            "matched_version": null
          },
          "verified": null,
          "protocol": false,
          "source": "sep47-meta",
          "anomaly": null
        },
        {
          "sep": 44,
          "declared": false,
          "inferred": {
            "status": "mismatch",
            "ruleset_version": "sep44-v0.2.1",
            "missing": [
              "sep-41",
              "transfer_memo"
            ],
            "mismatched": [],
            "matched_version": null
          },
          "verified": null,
          "protocol": false,
          "source": "interface-match",
          "anomaly": null
        },
        {
          "sep": 50,
          "declared": false,
          "inferred": {
            "status": "mismatch",
            "ruleset_version": "sep50-v0.2.0",
            "missing": [
              "approve_for_all",
              "get_approved",
              "is_approved_for_all",
              "owner_of",
              "token_uri"
            ],
            "mismatched": [
              {
                "fn": "approve",
                "reason": "types",
                "expected": {
                  "inputs": [
                    "Address",
                    "Address",
                    "u32",
                    "u32"
                  ],
                  "outputs": []
                },
                "actual": {
                  "inputs": [
                    "Address",
                    "Address",
                    "i128",
                    "u32"
                  ],
                  "outputs": []
                }
              },
              {
                "fn": "balance",
                "reason": "types",
                "expected": {
                  "inputs": [
                    "Address"
                  ],
                  "outputs": [
                    "u64"
                  ]
                },
                "actual": {
                  "inputs": [
                    "Address"
                  ],
                  "outputs": [
                    "i128"
                  ]
                }
              },
              {
                "fn": "transfer",
                "reason": "types",
                "expected": {
                  "inputs": [
                    "Address",
                    "Address",
                    "u32"
                  ],
                  "outputs": []
                },
                "actual": {
                  "inputs": [
                    "Address",
                    "MuxedAddress",
                    "i128"
                  ],
                  "outputs": []
                }
              },
              {
                "fn": "transfer_from",
                "reason": "types",
                "expected": {
                  "inputs": [
                    "Address",
                    "Address",
                    "Address",
                    "u32"
                  ],
                  "outputs": []
                },
                "actual": {
                  "inputs": [
                    "Address",
                    "Address",
                    "Address",
                    "i128"
                  ],
                  "outputs": []
                }
              }
            ],
            "matched_version": null
          },
          "verified": null,
          "protocol": false,
          "source": "interface-match",
          "anomaly": null
        },
        {
          "sep": 56,
          "declared": false,
          "inferred": {
            "status": "mismatch",
            "ruleset_version": "sep56-v0.1.2-r1",
            "missing": [
              "burn",
              "burn_from",
              "convert_to_assets",
              "convert_to_shares",
              "deposit",
              "max_deposit",
              "max_mint",
              "max_redeem",
              "max_withdraw",
              "preview_deposit",
              "preview_mint",
              "preview_redeem",
              "preview_withdraw",
              "query_asset",
              "redeem",
              "total_assets",
              "total_supply",
              "withdraw"
            ],
            "mismatched": [
              {
                "fn": "mint",
                "reason": "types",
                "expected": {
                  "inputs": [
                    "i128",
                    "Address",
                    "Address",
                    "Address"
                  ],
                  "outputs": [
                    "i128"
                  ]
                },
                "actual": {
                  "inputs": [
                    "Address",
                    "i128"
                  ],
                  "outputs": []
                }
              }
            ],
            "matched_version": null
          },
          "verified": null,
          "protocol": false,
          "source": "interface-match",
          "anomaly": null
        },
        {
          "sep": 61,
          "declared": false,
          "inferred": {
            "status": "mismatch",
            "ruleset_version": "sep61-v0.0.1",
            "missing": [
              "authorize_trustline",
              "is_authorized",
              "is_eligible"
            ],
            "mismatched": [],
            "matched_version": null
          },
          "verified": null,
          "protocol": false,
          "source": "interface-match",
          "anomaly": null
        }
      ],
      "changes": {
        "inferred": {
          "gained": [
            41
          ],
          "lost": [
            41
          ]
        }
      }
    }
  ],
  "parser_version": "1",
  "as_of_ledger": 5062910,
  "next_cursor": null
}
```

### Wasm evidence for a partial token

```text
GET /v1/wasm/2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880
```

```json
{
  "wasm_hash": "2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880",
  "meta": [
    {
      "key": "sep",
      "value": "41"
    },
    {
      "key": "rsver",
      "value": "1.98.1"
    },
    {
      "key": "rssdkver",
      "value": "28.0.0#48d506712f964094d14176e2f0b02afcd1054567"
    },
    {
      "key": "rssdk_spec_shaking",
      "value": "2"
    },
    {
      "key": "cliver",
      "value": "28.0.0#300aaf69ab100536678bdb641428b06f06b318ea"
    }
  ],
  "claims": [
    {
      "sep": 41,
      "source": "sep47-meta",
      "raw_token": "41",
      "anomaly": null
    }
  ],
  "anomalies": [],
  "interface_matches": [
    {
      "sep": 40,
      "ruleset_version": "sep40-v0.1.0",
      "status": "mismatch",
      "ok_count": 1,
      "missing": [
        "assets",
        "base",
        "lastprice",
        "price",
        "prices",
        "resolution"
      ],
      "mismatched": [],
      "matched_variants": {},
      "extra": [
        "mint",
        "name",
        "symbol",
        "approve",
        "balance",
        "upgrade",
        "transfer",
        "allowance",
        "__constructor",
        "transfer_from"
      ],
      "coverage": {
        "required_ok": 1,
        "optional_ok": 0,
        "extra": 10
      },
      "matched_version": null
    },
    {
      "sep": 41,
      "ruleset_version": "sep41-v0.5.2",
      "status": "partial",
      "ok_count": 8,
      "missing": [
        "burn",
        "burn_from"
      ],
      "mismatched": [],
      "matched_variants": {
        "transfer.inputs[1]": "MuxedAddress"
      },
      "extra": [
        "mint",
        "upgrade",
        "__constructor"
      ],
      "coverage": {
        "required_ok": 8,
        "optional_ok": 0,
        "extra": 3
      },
      "matched_version": null
    },
    {
      "sep": 44,
      "ruleset_version": "sep44-v0.2.1",
      "status": "mismatch",
      "ok_count": 0,
      "missing": [
        "sep-41",
        "transfer_memo"
      ],
      "mismatched": [],
      "matched_variants": {},
      "extra": [
        "mint",
        "upgrade",
        "__constructor"
      ],
      "coverage": {
        "required_ok": 8,
        "optional_ok": 0,
        "extra": 3
      },
      "matched_version": null
    },
    {
      "sep": 50,
      "ruleset_version": "sep50-v0.2.0",
      "status": "mismatch",
      "ok_count": 2,
      "missing": [
        "approve_for_all",
        "get_approved",
        "is_approved_for_all",
        "owner_of",
        "token_uri"
      ],
      "mismatched": [
        {
          "fn": "approve",
          "reason": "types",
          "expected": {
            "inputs": [
              "Address",
              "Address",
              "u32",
              "u32"
            ],
            "outputs": []
          },
          "actual": {
            "inputs": [
              "Address",
              "Address",
              "i128",
              "u32"
            ],
            "outputs": []
          }
        },
        {
          "fn": "balance",
          "reason": "types",
          "expected": {
            "inputs": [
              "Address"
            ],
            "outputs": [
              "u64"
            ]
          },
          "actual": {
            "inputs": [
              "Address"
            ],
            "outputs": [
              "i128"
            ]
          }
        },
        {
          "fn": "transfer",
          "reason": "types",
          "expected": {
            "inputs": [
              "Address",
              "Address",
              "u32"
            ],
            "outputs": []
          },
          "actual": {
            "inputs": [
              "Address",
              "MuxedAddress",
              "i128"
            ],
            "outputs": []
          }
        },
        {
          "fn": "transfer_from",
          "reason": "types",
          "expected": {
            "inputs": [
              "Address",
              "Address",
              "Address",
              "u32"
            ],
            "outputs": []
          },
          "actual": {
            "inputs": [
              "Address",
              "Address",
              "Address",
              "i128"
            ],
            "outputs": []
          }
        }
      ],
      "matched_variants": {},
      "extra": [
        "mint",
        "upgrade",
        "decimals",
        "allowance",
        "__constructor"
      ],
      "coverage": {
        "required_ok": 2,
        "optional_ok": 0,
        "extra": 5
      },
      "matched_version": null
    },
    {
      "sep": 56,
      "ruleset_version": "sep56-v0.1.2-r1",
      "status": "mismatch",
      "ok_count": 8,
      "missing": [
        "burn",
        "burn_from",
        "convert_to_assets",
        "convert_to_shares",
        "deposit",
        "max_deposit",
        "max_mint",
        "max_redeem",
        "max_withdraw",
        "preview_deposit",
        "preview_mint",
        "preview_redeem",
        "preview_withdraw",
        "query_asset",
        "redeem",
        "total_assets",
        "total_supply",
        "withdraw"
      ],
      "mismatched": [
        {
          "fn": "mint",
          "reason": "types",
          "expected": {
            "inputs": [
              "i128",
              "Address",
              "Address",
              "Address"
            ],
            "outputs": [
              "i128"
            ]
          },
          "actual": {
            "inputs": [
              "Address",
              "i128"
            ],
            "outputs": []
          }
        }
      ],
      "matched_variants": {
        "transfer.inputs[1]": "MuxedAddress"
      },
      "extra": [
        "upgrade",
        "__constructor"
      ],
      "coverage": {
        "required_ok": 8,
        "optional_ok": 0,
        "extra": 2
      },
      "matched_version": null
    },
    {
      "sep": 61,
      "ruleset_version": "sep61-v0.0.1",
      "status": "mismatch",
      "ok_count": 0,
      "missing": [
        "authorize_trustline",
        "is_authorized",
        "is_eligible"
      ],
      "mismatched": [],
      "matched_variants": {},
      "extra": [
        "mint",
        "name",
        "symbol",
        "approve",
        "balance",
        "upgrade",
        "decimals",
        "transfer",
        "allowance",
        "__constructor",
        "transfer_from"
      ],
      "coverage": {
        "required_ok": 0,
        "optional_ok": 0,
        "extra": 11
      },
      "matched_version": null
    }
  ],
  "contracts": [
    {
      "contract_id": "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAALGRU",
      "kind": "wasm",
      "wasm_hash": "2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880",
      "exec_ref": null,
      "archived": false
    }
  ],
  "next_cursor": null,
  "parse_status": "ok",
  "parse_error": null,
  "parser_version": "1",
  "interface_version": 28,
  "interface_prerelease": 0,
  "as_of_ledger": 5062910
}
```

### Toolchain statistics

```text
GET /v1/stats/toolchains
```

```json
{
  "network": "testnet",
  "measured_hashes": 5,
  "measured_contracts": 6,
  "toolchains": {
    "cliver": [
      {
        "version": "28.0.0#300aaf69ab100536678bdb641428b06f06b318ea",
        "hashes": 5,
        "contracts": 6,
        "declaring_hashes": 4,
        "declaring_contracts": 5,
        "sep41_match_hashes": 2,
        "sep41_match_contracts": 3,
        "declaring_pct_by_hash": 80,
        "declaring_pct_by_contract": 83.33,
        "sep41_match_pct_by_hash": 40,
        "sep41_match_pct_by_contract": 50
      }
    ],
    "rssdkver": [
      {
        "version": "28.0.0#48d506712f964094d14176e2f0b02afcd1054567",
        "hashes": 5,
        "contracts": 6,
        "declaring_hashes": 4,
        "declaring_contracts": 5,
        "sep41_match_hashes": 2,
        "sep41_match_contracts": 3,
        "declaring_pct_by_hash": 80,
        "declaring_pct_by_contract": 83.33,
        "sep41_match_pct_by_hash": 40,
        "sep41_match_pct_by_contract": 50
      }
    ],
    "rsver": [
      {
        "version": "1.98.1",
        "hashes": 5,
        "contracts": 6,
        "declaring_hashes": 4,
        "declaring_contracts": 5,
        "sep41_match_hashes": 2,
        "sep41_match_contracts": 3,
        "declaring_pct_by_hash": 80,
        "declaring_pct_by_contract": 83.33,
        "sep41_match_pct_by_hash": 40,
        "sep41_match_pct_by_contract": 50
      }
    ]
  },
  "sep41_ruleset_version": "sep41-v0.5.2",
  "parser_version": "1",
  "as_of_ledger": 5062910
}
```

### Loaded rule files

```text
GET /v1/rules
```

```json
{
  "rules": [
    {
      "sep": 40,
      "ruleset_version": "sep40-v0.1.0",
      "source": "stellar/stellar-protocol ecosystem/sep-0040.md, Draft v0.1.0; diffed against live text on 2026-11-21",
      "sha256": "f326d0ab501981b419506d54bfb27719633803190b2d8a919790469e52c6ac72",
      "required_functions": 7,
      "optional_functions": 0,
      "history_versions": []
    },
    {
      "sep": 41,
      "ruleset_version": "sep41-v0.5.2",
      "source": "stellar/stellar-protocol ecosystem/sep-0041.md, Version 0.5.2, Updated 2026-08-24; diffed against live text (commit 4db3e802b2) on 2026-10-07",
      "sha256": "9f42f15ea2e03e6f6e872dd62f719491f5a0abbb089f48dc2a1774eaeeb06305",
      "required_functions": 10,
      "optional_functions": 0,
      "history_versions": [
        "sep41-v0.3.0",
        "sep41-v0.1.0"
      ]
    },
    {
      "sep": 44,
      "ruleset_version": "sep44-v0.2.1",
      "source": "stellar/stellar-protocol ecosystem/sep-0044.md, Version 0.2.1, Updated 2024-09-09, Status Draft; file last changed in commit d4d17e6c73 (2025-06-17), master at 347763fe47; diffed against live text on 2026-12-23. The transfer event (fourth topic undefined) is not matched: no type can be required of it",
      "sha256": "1f3314a75cc368191de93a4f615579b39bfcf9738be55f58c06b8727748cdeb5",
      "required_functions": 1,
      "optional_functions": 0,
      "history_versions": []
    },
    {
      "sep": 50,
      "ruleset_version": "sep50-v0.2.0",
      "source": "stellar/stellar-protocol ecosystem/sep-0050.md, Version 0.2.0, Updated 2026-12-11, commit 347763fe47; events quoted from its Events section, functions unchanged since Version 0.1.0; diffed against live text on 2026-12-20",
      "sha256": "149cf9c49010f40341deb5e81573cc412e83e9ff422fd2262546e7d4e06d6e25",
      "required_functions": 11,
      "optional_functions": 0,
      "history_versions": []
    },
    {
      "sep": 56,
      "ruleset_version": "sep56-v0.1.2-r1",
      "source": "stellar/stellar-protocol ecosystem/sep-0056.md, Version 0.1.2, Updated 2026-11-16, commit 23d0cd3daa; events quoted from its Events section (r1 adds them); diffed against live text on 2026-12-20",
      "sha256": "b7198e5f74971e5f74dd8a459027c3948554658cfc44a63e1882e60e9717bdca",
      "required_functions": 27,
      "optional_functions": 0,
      "history_versions": []
    },
    {
      "sep": 61,
      "ruleset_version": "sep61-v0.0.1",
      "source": "stellar/stellar-protocol ecosystem/sep-0061.md, Version 0.0.1 (Draft), Updated 2026-09-30, commit 7a59fafa2e; Trustline Authorizer interface from section 3 (authorize_trustline; the Read interface is_eligible and is_authorized; the SHOULD reads is_paused and sac); diffed against live text on 2026-12-23",
      "sha256": "9df63954c09dd09753e72a007bfd4a95380656187b1d8b75ff54514114eeb27f",
      "required_functions": 3,
      "optional_functions": 2,
      "history_versions": []
    }
  ]
}
```

<!-- END fixture snapshots -->

See the [million-claim benchmark](query-benchmark.md) and [dependency review](dependency-review.md) for measured query latency and security checks.

## Upgrade stream session capture

Captured on 9 October 2026 against the local validation server seeded with the
200-contract testnet sample. The upgrade stream is a Server-Sent Events (SSE)
endpoint; each event carries the ledger number as `id` and a `VersionChange` JSON
object as `data`. Pass the last seen `id` back as `Last-Event-ID` to resume after
a disconnection.

```sh
curl --fail --silent --show-error --no-buffer \
  -H 'Accept: text/event-stream' \
  'http://127.0.0.1:8080/v1/events/upgrades?since=5062909'
```

```text
id: 5062910
data: {"contract_id":"CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAALGRU","network":"testnet","from_wasm_hash":"1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96","to_wasm_hash":"2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880","ledger":5062910}
```

The stream stays open and delivers further events as new upgrades are indexed. When
there are no upgrades in the requested range the response is empty until more ledgers
are synced. With `--follow` the connection is kept alive by SSE comments (`:`).

**Resume after disconnect.** The client records the last `id` it received and sends
it as `Last-Event-ID` on reconnect; `since` is an alternative query-string form:

```sh
# Reconnect from ledger 5062910 (the last id seen):
curl --fail --silent --show-error --no-buffer \
  -H 'Accept: text/event-stream' \
  -H 'Last-Event-ID: 5062910' \
  'http://127.0.0.1:8080/v1/events/upgrades'
```

**Retry with backoff.** For long-lived clients, wrap the curl call in a retry loop:

```sh
last_id=""
while true; do
  if [ -n "$last_id" ]; then
    curl --fail --silent --show-error --no-buffer \
      -H 'Accept: text/event-stream' \
      -H "Last-Event-ID: $last_id" \
      'http://127.0.0.1:8080/v1/events/upgrades' \
      | while IFS= read -r line; do
          echo "$line"
          if [[ "$line" == id:* ]]; then last_id="${line#id: }"; fi
        done
  else
    curl --fail --silent --show-error --no-buffer \
      -H 'Accept: text/event-stream' \
      'http://127.0.0.1:8080/v1/events/upgrades' \
      | while IFS= read -r line; do
          echo "$line"
          if [[ "$line" == id:* ]]; then last_id="${line#id: }"; fi
        done
  fi
  echo "reconnecting in 5s…" >&2
  sleep 5
done
```

For running the upgrade stream behind a reverse proxy, see
[Self-hosting: upgrade stream behind a reverse proxy](self-hosting.md#upgrade-stream-behind-a-reverse-proxy).

## Python client example (issue #47)

The snippet below uses only the Python standard library. It paginates through
all inferred SEP-41 contracts, distinguishes empty results from errors, and
handles 400, 404 and 429 responses without conflating them. Run it against the
local validation server (`sep47idx serve`) described in this document.

```python
"""
Paginate inferred SEP-41 contracts from a local soroindex server.

Usage:
    python3 client.py [base_url]

Default base_url: http://127.0.0.1:8080
"""
import json
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from typing import Any, Optional

BASE_URL = sys.argv[1] if len(sys.argv) > 1 else "http://127.0.0.1:8080"
TIMEOUT = 10  # seconds


def get(path: str, params: Optional[dict[str, str]] = None) -> Any:
    """GET path with explicit timeout; raises on network error."""
    url = BASE_URL + path
    if params:
        url += "?" + urllib.parse.urlencode(params)
    req = urllib.request.Request(url, headers={"Accept": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=TIMEOUT) as resp:
            return json.loads(resp.read())
    except urllib.error.HTTPError as exc:
        body = exc.read().decode("utf-8", errors="replace")
        if exc.code == 400:
            raise ValueError(f"bad request: {body}") from exc
        if exc.code == 404:
            raise LookupError(f"not found: {body}") from exc
        if exc.code == 429:
            retry_after = int(exc.headers.get("Retry-After", "5"))
            print(f"rate limited — waiting {retry_after}s", file=sys.stderr)
            time.sleep(retry_after)
            return get(path, params)  # one retry
        raise RuntimeError(f"HTTP {exc.code}: {body}") from exc


def list_inferred_sep41(limit: int = 50) -> None:
    params: dict[str, str] = {"implements": "41", "tier": "inferred", "limit": str(limit)}
    page = 0
    total = 0
    while True:
        data = get("/v1/contracts", params)
        contracts = data.get("contracts", [])
        if page == 0 and not contracts:
            print("No inferred SEP-41 contracts found.")
            return
        for c in contracts:
            tier_label = "inferred"
            if c.get("archived"):
                tier_label = "archived"
            print(f"  {c['contract_id']}  kind={c['kind']}  tier={tier_label}")
            total += 1
        cursor = data.get("next_cursor")
        if not cursor:
            break
        params = {"implements": "41", "tier": "inferred", "limit": str(limit), "cursor": cursor}
        page += 1
    print(f"\nTotal: {total} contracts across {page + 1} page(s).")


if __name__ == "__main__":
    list_inferred_sep41()
```

Output from the local validation server (200-contract testnet sample):

```text
  CAEWTQQW3RGKV67IK2K64BNXRFUYTPNIDKSTGZULV3E3JQMQQECTBRCR  kind=wasm  tier=inferred
  CAEXK2QQJYJLQPWZKWEPJMHL73VD5PPLJVKC6WMJL3W5YMDQ2EKNMJZJ  kind=wasm  tier=inferred
  ... (27 inferred contracts total)

Total: 27 contracts across 1 page(s).
```

The server returns `[]` with `200 OK` when a valid query matches nothing, so an
empty `contracts` array is not an error. Only a `4xx` status is a problem.
Cursors are opaque base64url strings; pass them back unchanged with the same
filter parameters.

## Browser client example (issue #48)

The snippet below runs entirely in a browser. It uses `fetch` with an
`AbortController` for cancellation, displays each trust tier with its evidence
caveats, and follows opaque cursors. It is a local development tool, not a
hosted production deployment; replace `BASE_URL` with your server address.

```html
<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <title>soroindex browser client</title>
</head>
<body>
  <label>SEP: <input id="sep" value="41" size="4"></label>
  <select id="tier">
    <option value="inferred">inferred</option>
    <option value="declared">declared</option>
    <option value="verified">verified</option>
    <option value="protocol">protocol</option>
  </select>
  <button id="load">Load</button>
  <button id="cancel" disabled>Cancel</button>
  <pre id="out"></pre>

  <script type="module">
    const BASE_URL = 'http://127.0.0.1:8080';
    const out = document.getElementById('out');
    let controller = null;

    // Trust-tier caveats shown next to each contract row.
    const TIER_NOTES = {
      inferred:  'interface match only — no declaration',
      declared:  'self-declared via sep meta',
      verified:  'declaration + passing suite — not a security audit',
      protocol:  'SAC or other protocol contract',
    };

    function tierLabel(tier, contract) {
      let label = tier;
      if (contract.archived) label += ' [archived]';
      const note = TIER_NOTES[tier] ?? '';
      return note ? `${label} (${note})` : label;
    }

    async function loadPage(params, signal) {
      const url = BASE_URL + '/v1/contracts?' + new URLSearchParams(params);
      const resp = await fetch(url, { signal });
      if (resp.status === 429) {
        const wait = Number(resp.headers.get('Retry-After') ?? 5);
        out.textContent += `\nRate limited — waiting ${wait}s…`;
        await new Promise(r => setTimeout(r, wait * 1000));
        return loadPage(params, signal); // one retry
      }
      if (!resp.ok) {
        const body = await resp.text();
        throw new Error(`HTTP ${resp.status}: ${body}`);
      }
      return resp.json();
    }

    document.getElementById('load').addEventListener('click', async () => {
      if (controller) controller.abort();
      controller = new AbortController();
      const { signal } = controller;
      document.getElementById('cancel').disabled = false;
      out.textContent = '';

      const sep  = document.getElementById('sep').value.trim();
      const tier = document.getElementById('tier').value;
      let params = { implements: sep, tier, limit: '50' };
      let total = 0;

      try {
        while (true) {
          const data = await loadPage(params, signal);
          const contracts = data.contracts ?? [];
          if (total === 0 && contracts.length === 0) {
            out.textContent = 'No results.';
            break;
          }
          for (const c of contracts) {
            out.textContent += `${c.contract_id}  ${tierLabel(tier, c)}\n`;
            total++;
          }
          if (!data.next_cursor) {
            out.textContent += `\n— ${total} contract(s) total —`;
            break;
          }
          // Pass opaque cursor back unchanged with the same filter parameters.
          params = { implements: sep, tier, limit: '50', cursor: data.next_cursor };
        }
      } catch (err) {
        if (err.name === 'AbortError') {
          out.textContent += '\n[cancelled]';
        } else {
          out.textContent += `\nError: ${err.message}`;
        }
      } finally {
        document.getElementById('cancel').disabled = true;
        controller = null;
      }
    });

    document.getElementById('cancel').addEventListener('click', () => {
      controller?.abort();
    });
  </script>
</body>
</html>
```

Tested locally against the validation server. The tier selector drives the
`tier=` query parameter; `inferred` returns contracts whose interface matches
the SEP rule but that have not explicitly declared it. `verified` requires a
current hash, a declaration, and the latest passing suite result. `archived`
contracts are excluded from live counts but their detail pages remain readable.
The snippet does not add `--rate-limit` to the server flags, but the client
handles `429` with a single `Retry-After` sleep before retrying.

CORS is served for GET requests by default (`--cors` is on). POST and other
write methods return a JSON `{"error": ...}` response.
