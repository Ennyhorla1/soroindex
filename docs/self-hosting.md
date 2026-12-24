# Self-hosting

A multi-stage Dockerfile is implemented and tested locally. It builds a static binary with Go 1.27.5 and runs in digest-pinned distroless as UID/GID 65532. No registry image or release binary has been published yet.

## Build

Go 1.27.5, with `CGO_ENABLED=0`; SQLite is the pure-Go `modernc.org/sqlite` driver.

```sh
git clone https://github.com/Soroban-CII/soroindex
cd soroindex
CGO_ENABLED=0 go build -o sep47idx ./cmd/sep47idx
```

## Configure

Every flag can come from an environment variable (see [CLI reference](cli.md)):

| Variable | Use |
| --- | --- |
| `SEP47IDX_NETWORK` | `mainnet`, `testnet`, or `futurenet` |
| `SEP47IDX_RPC_URL` | RPC endpoint; required for mainnet. Comma-separate several URLs for failover (see below) |
| `SEP47IDX_DB` | Database path |
| `SEP47IDX_RPC_TIMEOUT`, `SEP47IDX_RPC_CONCURRENCY` | RPC tuning |
| `SEP47IDX_SQLITE_CACHE_KIB`, `SEP47IDX_SQLITE_MMAP_MIB`, `SEP47IDX_SQLITE_BUSY_TIMEOUT`, `SEP47IDX_SQLITE_WAL_AUTOCHECKPOINT` | SQLite tuning for `sync` and `serve` (see below) |
| `SEP47IDX_ADDR` | HTTP listen address (default `:8080`) |
| `SEP47IDX_RATE_LIMIT` | Requests per minute per peer IP; 0 disables |
| `SEP47IDX_CORS_ALLOWED_ORIGINS` | Comma-separated exact browser origins; unset allows all |
| `SEP47IDX_READ_HEADER_TIMEOUT` | Maximum time to read request headers (default 5s) |
| `SEP47IDX_READ_TIMEOUT` | Maximum time to read request body (default 20s) |
| `SEP47IDX_WRITE_TIMEOUT` | Maximum time to write response (default 20s) |
| `SEP47IDX_IDLE_TIMEOUT` | Maximum time to wait for next request on keep-alive (default 60s) |
| `SEP47IDX_MAX_HEADER_BYTES` | Maximum size of request headers in bytes (default 16384) |
| `SEP47IDX_MAX_WASM_BYTES`, `SEP47IDX_MAX_SECTION_BYTES`, `SEP47IDX_MAX_SECTIONS` | Parser limits (see below) |
| `SEP47IDX_MAX_XDR_DEPTH`, `SEP47IDX_MAX_XDR_BASE64_BYTES` | XDR decode limits (see below) |
| `SEP47IDX_RPC_HEADER_NAME` | Header name for authenticated RPC providers (e.g. `Authorization`) |
| `SEP47IDX_RPC_HEADER_VALUE` | Secret value for the header; never logged or stored |

Stellar's docs list mainnet RPC providers. Several public endpoints answered a 200-key `getLedgerEntries` call correctly on 7 October 2026, among them `https://soroban-rpc.mainnet.stellar.gateway.fm`, which the mainnet census used. Futurenet has a public SDF RPC at `https://rpc-futurenet.stellar.org`.

## RPC failover

`sync`, `serve` and `phase0` accept more than one RPC provider. Repeat `--rpc-url`, or put several URLs in `SEP47IDX_RPC_URL` separated by commas:

```sh
sep47idx sync --network mainnet --follow \
  --rpc-url https://rpc-a.example --rpc-url https://rpc-b.example
SEP47IDX_RPC_URL=https://rpc-a.example,https://rpc-b.example sep47idx serve --network mainnet
```

One URL behaves exactly as before. With several:

- **Order.** The first URL is preferred; later URLs are tried in the order given only when an earlier one fails. Duplicates and blank entries are ignored.
- **Network check.** Before a provider's data is used for the first time, the pool calls `getNetwork`. A provider that serves a different network is dropped for the life of the process, with a warning that names its host and the passphrase it returned. If no provider serves the configured network, the call fails; the index never reads another network's data.
- **Retries.** Each provider keeps the client's own retry policy (exponential backoff with jitter on 429, 5xx and timeouts). Only after a provider has exhausted its attempts does the pool move to the next one. A provider that was merely unreachable is tried again on later calls, so it comes back on its own.
- **Credentials.** `--rpc-header-name` and `--rpc-header-value` are sent to every provider. Use one value that all of them accept, or run separate processes.
- **Logs.** Warnings name the provider host only, never the full URL, because URLs often carry API keys in the path.
- **doctor.** `sep47idx doctor` checks each provider and reports `rpc[1]`, `rpc[2]` and so on in failover order, then an `rpc` line that passes when at least one provider is usable. A provider that is down or on the wrong network fails its own line, so a dead standby shows up before it is needed. The `lag` check uses the first healthy provider.

Not every command uses the pool: `check`, `seed`, `stats` and `inspect` still use the first URL.

## SQLite tuning

`sync` and `serve` take four SQLite settings. Each has a flag and an environment variable, and an out-of-range value stops the command at startup with `invalid sqlite pragma`.

| Flag | Environment variable | Meaning |
| --- | --- | --- |
| `--sqlite-cache-kib` | `SEP47IDX_SQLITE_CACHE_KIB` | Page cache per connection, KiB |
| `--sqlite-mmap-mib` | `SEP47IDX_SQLITE_MMAP_MIB` | Memory-mapped read size, MiB; `-1` turns it off |
| `--sqlite-busy-timeout` | `SEP47IDX_SQLITE_BUSY_TIMEOUT` | Wait on a lock before failing |
| `--sqlite-wal-autocheckpoint` | `SEP47IDX_SQLITE_WAL_AUTOCHECKPOINT` | WAL pages that trigger a checkpoint; `-1` turns it off |

The first three apply to every connection. `wal-autocheckpoint` needs write access, so `serve`'s read-only connections never receive it. The defaults and the measurements behind them are in [Sync throughput benchmark](sync-benchmark.md) and [Million-claim query benchmark](query-benchmark.md).

## Authenticated RPC providers

Paid and rate-limited RPC providers often require an API key sent as an HTTP
header. Set `SEP47IDX_RPC_HEADER_NAME` to the header name and
`SEP47IDX_RPC_HEADER_VALUE` to the secret. Both must be set together.

```sh
export SEP47IDX_RPC_HEADER_NAME=Authorization
export SEP47IDX_RPC_HEADER_VALUE="Bearer <token>"
sep47idx sync --network mainnet --rpc-url https://rpc.example.com
```

The value is **never** written to `sync_state`, never included in log
messages, and never included in error strings. URLs with embedded credentials
(the `user:password@host` form) are rejected at startup; use the header
variables instead.

### HTTP server hardening

The server enforces timeouts and header limits to protect against slowloris and resource exhaustion attacks. The defaults are conservative for a public API; adjust them if clients need longer request or response times.

| Flag | Env var | Default | Purpose |
| --- | --- | --- | --- |
| `--read-header-timeout` | `SEP47IDX_READ_HEADER_TIMEOUT` | 5s | Limits how long a client can take to send headers. A slow header sender is disconnected. |
| `--read-timeout` | `SEP47IDX_READ_TIMEOUT` | 20s | Limits total time to read the request body. |
| `--write-timeout` | `SEP47IDX_WRITE_TIMEOUT` | 20s | Limits time to write the response. A slow reader is disconnected. |
| `--idle-timeout` | `SEP47IDX_IDLE_TIMEOUT` | 60s | Maximum idle keep-alive time before closing the connection. |
| `--max-header-bytes` | `SEP47IDX_MAX_HEADER_BYTES` | 16384 | Maximum combined size of request headers. Oversized headers are rejected. |

All timeouts accept Go duration strings (e.g. `30s`, `1m`). Set to `0` to disable a timeout, but this is not recommended for a public endpoint. Graceful shutdown on SIGTERM/SIGINT waits up to 10 seconds for in-flight requests to complete before forcing connections closed.

### Parser and XDR limits

Wasm modules and XDR from the network are untrusted input. Five limits bound what one input may make the indexer allocate or loop over. They are accepted by the commands that parse: `sync`, `phase0`, `inspect` and `check`. Every size accepts a plain byte count or a suffix (`4MiB`, `512KiB`, `2MB`).

| Flag | Env var | Default | Hard cap | Purpose |
| --- | --- | --- | --- | --- |
| `--max-wasm-bytes` | `SEP47IDX_MAX_WASM_BYTES` | 1MiB | 64MiB | Largest Wasm module parsed. Checked before the module is walked, and it also sizes the base64 cap on the `CONTRACT_CODE` entry that carries it, so raising this one value is enough to index a larger module. |
| `--max-section-bytes` | `SEP47IDX_MAX_SECTION_BYTES` | 256KiB | `--max-wasm-bytes` | Largest `contractmetav0` or `contractspecv0` payload, after repeated sections of one name are joined. Sections the parser does not read are skipped and never counted. |
| `--max-sections` | `SEP47IDX_MAX_SECTIONS` | 10000 | `--max-wasm-bytes`/2 | How many sections one module may have. A section costs at least two bytes on the wire, so a larger value could never be reached. |
| `--max-xdr-depth` | `SEP47IDX_MAX_XDR_DEPTH` | 500 | 1500 | XDR nesting depth. The cap is the XDR decoder's own maximum (`DecodeDefaultMaxDepth` in `github.com/stellar/go-xdr/xdr3`); above it, nothing more is accepted and only the recursion grows. |
| `--max-xdr-base64-bytes` | `SEP47IDX_MAX_XDR_BASE64_BYTES` | 64MiB | 256MiB | Largest base64 XDR string decoded. Ledger metadata is the largest such string, so this bounds it directly; the smaller per-purpose caps (contract code, contract data entries) are clamped by it but not raised to it. The cap is the largest RPC response body the client reads, since no field can be longer than the body carrying it. |

Base64 costs four bytes for every three, so a module above about 48MiB also needs `--max-xdr-base64-bytes` raised past its 64MiB default; below that, `--max-wasm-bytes` alone is enough.

A value of zero, a negative number, an unparseable size, or anything above a hard cap is refused at startup, before the database is opened or a ledger is read:

```text
$ sep47idx sync --max-wasm-bytes 65MiB --start-ledger 1
sep47idx sync: --max-wasm-bytes: invalid limit: MaxWasmBytes is 68157440, want at most 67108864 bytes, the hard cap
$ echo "exit=$?"
exit=1
```

The limits a sync ran with are recorded in `sync_state` and printed by `stats`, so an operator can confirm that a change took effect and see what stored data was parsed with. An index synced before this was recorded says so rather than showing the current defaults.

```text
$ sep47idx stats --db testnet.db
...
Limits (recorded by the last sync): wasm 2MiB, section 512KiB, sections 4096, xdr depth 250, xdr base64 32MiB
```

**The trade-off.** Each limit is the amount of memory and CPU that one hostile or broken input is allowed to ask for, multiplied by `--rpc-concurrency`, because that many modules and responses are in flight at once. Raising `--max-wasm-bytes` to 64MiB with four workers lets a crafted contract push the indexer towards a quarter of a gigabyte of live Wasm buffers; raising `--max-xdr-base64-bytes` does the same for ledger metadata, which is already the largest thing the indexer holds. Nothing in the limits changes what is *trusted*: bytes are still only parsed, never executed, and every length read from untrusted input is still checked against the bytes remaining and against the configured maximum before anything is allocated. What changes is the ceiling on the damage one input can do.

Weigh three things before raising a limit:

- **Is it reachable?** The largest module in the committed mainnet census is 130,278 bytes (`report/mainnet-raw.csv`, 7 October 2026), so the 1MiB default is already about eight times the real maximum. A module cannot exceed the network's own contract-size setting, whatever this flag says.
- **What is the process's memory budget?** Multiply the new limit by `--rpc-concurrency`, and leave room for the SQLite page cache. A container with a hard memory limit will be killed, not slowed, when it is wrong.
- **Is the index public?** The API process parses nothing, so raising these limits does not widen the HTTP surface. The exposure is on the host that runs `sync`.

Lowering a limit is safe for the indexer and costs only coverage: a module over `--max-wasm-bytes` is stored with `parse_status = 'error'` and its parse error, so it is counted and visible rather than silently dropped, and it declares nothing. A Wasm that was already analyzed is not parsed again, so lowering a limit does not rewrite rows that are already stored. If you are unsure, lower rather than raise, and read `stats` to see what the last sync used.

## Seed

An index starts from a seed: a CSV with a `contract_id` column. For mainnet, export Q2 of [`scripts/hubble-export.sql`](https://github.com/Soroban-CII/soroindex/blob/main/scripts/hubble-export.sql) from BigQuery, or run `phase0` and use its `mainnet-contracts.csv`.

### Validate before syncing

Use `sep47idx seed --check <file>` to do a **dry run** against the RPC before writing to the database. It reads every instance entry in the same batches that `sync --seed` uses and reports totals without touching the database:

```sh
sep47idx seed --network mainnet --rpc-url <url> --check mainnet-contracts.csv
```

Example output:

```text
rows: 156173 unique (0 duplicate); latest_ledger: 54823110
found: 154801  not_found: 1372
kinds: wasm: 148922  wasm_ref: 4521  sac: 1358
```

If the file contains invalid contract IDs the command lists them, exits non-zero, and makes **no** network calls:

```text
invalid: row 3: "GABCD123" is not a contract ID
```

If you supplied a `wasm_hash` column and an instance's on-chain hash differs from the hint, that row is counted as `hint_mismatch` rather than `found`. Correct the hash or remove the column before seeding.

The exit code is 0 when no invalid IDs are found, 1 otherwise. Use `--json` to get a machine-readable `SeedCheckResult` object.

```sh
sep47idx sync --network mainnet --rpc-url <url> --seed mainnet-contracts.csv
```

On 7 October 2026 a seed of all 156,173 mainnet contracts through a public endpoint ran about 1.4 seconds per batch of 200 contracts; a resumed run over the same list took 18 minutes, and the database was 85 MB. Seeding is idempotent; if it stops, run it again.

For current mainnet figures (seed time, database size, memory, RPC requests and bandwidth for seeding, following, catching up, backups and API load) and the sizing advice that follows from them, see [Operating at scale](operating-at-scale.md). Without a Google Cloud account, `scripts/archivecensus` builds the mainnet seed list from the public history archive instead of Hubble.

## Backups

The index is one SQLite file per network in WAL mode. Use `sep47idx backup` to create a consistent snapshot that is safe to run while `sync` is writing.

```sh
sep47idx backup --network mainnet --out data/mainnet-backup.db
# backup written to data/mainnet-backup.db (schema_version=N, last_ledger=M, elapsed=2.1s)
```

`backup` uses SQLite's `VACUUM INTO` statement, which opens an exclusive read transaction on the source and writes a defragmented copy. It does **not** block concurrent writes: WAL-mode writers continue normally during the snapshot. After the file is written, `backup` opens it read-only and validates the network passphrase, schema version and committed ledger. If validation fails the destination file is removed.

The destination path must not already exist; SQLite refuses to overwrite an existing file. To rotate backups, choose a timestamped name or move the previous file first.

**Restore** by replacing the live database file while sync is stopped, then restarting sync. A snapshot records its network passphrase and schema version and refuses to open for a different network.

**Bootstrapping from a snapshot**

If you have a published database snapshot (produced by `sep47idx export`), you can start a new index from it without needing BigQuery access. This is useful for self-hosters who want to avoid the hours-long Hubble export process.

```sh
# Verify and copy a snapshot into place
sep47idx bootstrap --snapshot /path/to/export-directory
# After bootstrap, sync resumes from the snapshot's last_ledger
sep47idx sync --network testnet --db data/testnet.db
```

The `bootstrap` command verifies the snapshot's integrity before use:
- **SHA-256 from manifest**: Each CSV file's hash is checked against `manifest.json`
- **Network passphrase**: The snapshot's network must match the configured network
- **Schema version**: The snapshot's schema version must match the binary's known schema

If any verification fails, the command aborts without touching the target database.

After a successful bootstrap, incremental `sync` will resume from the snapshot's recorded `last_ledger`. If the snapshot is older than the RPC's retained history, `sync` will report `ErrRetentionGap` and suggest seeding or backfilling.

`sep47idx backup` can be used to create a consistent snapshot while `sync` is running. See the [Backups](#backups) section for details.

**Note:** `sep47idx maintenance` should be run before a backup you intend to keep long-term. Maintenance checkpoints the WAL, reclaims free pages and refreshes query statistics, leaving the database in the smallest and most consistent state.

## Maintenance

`sep47idx maintenance` checks integrity, refreshes the query planner's
statistics (`ANALYZE`) and reclaims free pages. Run it monthly, after a large
reseed, and before taking a backup you intend to keep. The
[CLI reference](cli.md#maintenance) shows a captured run.

1. Stop the sync process (`sync --follow`). Maintenance takes the write lock and
   refuses to start while a sync batch holds it. A follow process idle between
   batches is not detected, and its next batch would fail after its 10 s busy
   timeout if maintenance were still running.
2. Run it against the same database and network as the sync:

   ```sh
   sep47idx maintenance --network mainnet --db data/mainnet.db
   ```

3. Exit 0 means every step passed. Exit 1 with `integrity_check` problems means
   the file is damaged: maintenance changed nothing else. Keep it for diagnosis,
   restore the last good backup, and resume sync from it.
4. Start sync again.

The API can keep serving throughout; it opens the database read-only.

A database created by `sync` has `auto_vacuum` off, so SQLite cannot vacuum it
incrementally, and maintenance says so. To switch it on, run once with
`--enable-incremental-vacuum`. That does one full `VACUUM`, which rewrites the
file and needs free disk about the size of the database. Later runs vacuum
incrementally inside the locked transaction.

`ANALYZE` changes the statistics the query planner uses. The query-plan tests
in `internal/store/queryplan_test.go` assert the plans on an analyzed fixture,
so an analyzed index plans the same way the tests check
([query plans](query-plans.md)).

## Run the API

Seed an index before serving. `serve` opens it read-only; run synchronization as a
separate process. The API does not migrate or populate the database. Mainnet
requires an explicit RPC URL and the RPC network must match the database.

The [CLI reference](cli.md) records the tested start command. The [API reference](api.md)
contains requests and responses from the real testnet seed.

## Systemd units

These units run the API and the sync worker as an unprivileged service with
systemd sandboxing. Install the binary as `/usr/local/bin/sep47idx`, create
the user with `useradd --system --home-dir /var/lib/sep47idx --create-home
sep47idx`, and change `testnet` and the RPC URL to suit your deployment.

Seed the index once by hand before starting the worker (see
[Seed](#seed)). The unit does not pass `--seed`, so a restart resumes
from `last_ledger` instead of re-reading the seed file.

### sep47idx-sync.service

```ini
[Unit]
Description=Soroban contract index sync worker
After=network-online.target
Wants=network-online.target

[Service]
User=sep47idx
Group=sep47idx
WorkingDirectory=/var/lib/sep47idx
ExecStart=/usr/local/bin/sep47idx sync \
  --network testnet \
  --db /var/lib/sep47idx/testnet.db \
  --rpc-url https://soroban-testnet.stellar.org \
  --follow \
  --interval 10s
Restart=on-failure
RestartSec=5

# Sandboxing: the whole file system is read-only except the data directory,
# which sync writes.
ProtectSystem=strict
ReadWritePaths=/var/lib/sep47idx
ProtectHome=true
PrivateTmp=true
NoNewPrivileges=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true

[Install]
WantedBy=multi-user.target
```

### sep47idx-serve.service

```ini
[Unit]
Description=Soroban contract index HTTP API
After=network-online.target sep47idx-sync.service
Wants=network-online.target

[Service]
User=sep47idx
Group=sep47idx
WorkingDirectory=/var/lib/sep47idx
ExecStart=/usr/local/bin/sep47idx serve \
  --network testnet \
  --db /var/lib/sep47idx/testnet.db \
  --rpc-url https://soroban-testnet.stellar.org \
  --addr 127.0.0.1:8080 \
  --rate-limit 100 \
  --wait-for-db 30s
Restart=on-failure
RestartSec=5

# serve needs no write access: ProtectSystem=strict leaves the data
# directory read-only. It reads the -wal and -shm files sync keeps there
# (see "Read-only database access" below), and --wait-for-db covers the
# window before sync has opened the database.
ProtectSystem=strict
ReadOnlyPaths=/var/lib/sep47idx
ProtectHome=true
PrivateTmp=true
NoNewPrivileges=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true

[Install]
WantedBy=multi-user.target
```

`serve` binds to `127.0.0.1` here. Put a reverse proxy in front of it to
publish the API. Every flag can be moved into an `Environment=` line using
its `SEP47IDX_` variable instead.

### Read-only database access

`serve` opens the database with SQLite's `mode=ro` and needs no write access
to the database file, its `-wal` and `-shm` files, or their directory. This
holds for the read-only volume in `compose.yaml` and for `ReadOnlyPaths=` in
the unit above.

SQLite readers in WAL mode normally write the `-shm` index. A reader that
cannot (SQLite 3.22 or later, which the `modernc.org/sqlite` driver bundles)
opens `-shm` read-only and rebuilds a private index from the `-wal` file on
each read. It still sees every batch sync commits, before and after a
checkpoint copies them into the database file.

There is one condition: the `-wal` and `-shm` files must exist. They exist
while sync has the database open. When the last writer closes cleanly,
SQLite checkpoints and deletes them. A reader opened after that, with no way
to create them, fails with `ErrReadOnlyNoWAL` until sync opens the database
again. An already running `serve` is not affected, because its open
connection keeps the writer from deleting the files. With `--wait-for-db`,
`serve` retries this error for the given duration rather than exiting. So
run sync continuously (`--follow`) next to a read-only `serve`, as both
`compose.yaml` and the units above do. Alternatively, give `serve` write
access to the directory so it can create the files itself.

`internal/store/readonly_mount_test.go` and
`internal/store/readonly_mount_unix_test.go` reproduce both cases as a
non-root user against a read-only directory:

```text
$ go test ./internal/store -run 'TestReadOnlyOpen' -count=1 -v
```

## Upgrade stream behind a reverse proxy

The upgrade stream (`/v1/events/upgrades`) is a Server-Sent Events (SSE) endpoint.
Most reverse proxies buffer responses by default, which delays or entirely suppresses
SSE delivery to clients. The snippets below disable buffering, set long read timeouts,
and keep the upstream connection alive.

The API server must be accessible from the proxy. Adjust the `upstream` address and
the `proxy_pass` / `reverse_proxy` directive to match your deployment.

### nginx

```nginx
upstream soroindex {
    server 127.0.0.1:8080;
    keepalive 16;
}

server {
    listen 443 ssl;
    server_name index.example.com;

    # TLS configuration omitted — add your certificate here.

    location /v1/events/upgrades {
        proxy_pass         http://soroindex;
        proxy_http_version 1.1;
        proxy_set_header   Connection "";          # keep-alive to upstream
        proxy_set_header   Host $host;
        proxy_set_header   X-Real-IP $remote_addr;

        # Disable all buffering so SSE frames reach the client immediately.
        proxy_buffering    off;
        proxy_cache        off;
        proxy_read_timeout 86400s;                 # 24 h; tune to your idle timeout
        chunked_transfer_encoding on;
    }

    location / {
        proxy_pass         http://soroindex;
        proxy_http_version 1.1;
        proxy_set_header   Connection "";
        proxy_set_header   Host $host;
        proxy_set_header   X-Real-IP $remote_addr;
        proxy_buffering    on;
        proxy_read_timeout 30s;
    }
}
```

Key settings for SSE:

- `proxy_buffering off` — nginx delivers bytes to the client as they arrive.
- `proxy_http_version 1.1` and `Connection ""` — reuses the upstream TCP connection.
- `proxy_read_timeout 86400s` — prevents nginx from closing an idle SSE connection
  after the default 60 s. Match this to `SEP47IDX_IDLE_TIMEOUT` or longer.

### Caddy

```caddy
index.example.com {
    # TLS is automatic with Caddy; remove this block to use a manual certificate.

    @sse path /v1/events/upgrades
    handle @sse {
        reverse_proxy 127.0.0.1:8080 {
            transport http {
                # Keep the upstream connection open for the stream duration.
                keepalive             90s
                keepalive_idle_conns  8
                read_buffer           0       # disable read buffering for SSE
            }
            # Flush every frame to the client immediately.
            flush_interval -1
        }
    }

    handle {
        reverse_proxy 127.0.0.1:8080
    }
}
```

Key settings for SSE:

- `flush_interval -1` — Caddy flushes each write immediately instead of buffering.
- `read_buffer 0` — disables the transport read buffer so frames arrive without delay.
- `keepalive` and `keepalive_idle_conns` — prevent the upstream connection from being
  torn down between events.

### Notes

- The API server's own `SEP47IDX_IDLE_TIMEOUT` (default 60 s) closes connections that
  produce no data for that long. Set it longer than the proxy's read timeout, or use
  the `--follow` mode which sends SSE keep-alive comments periodically.
- Clients should implement reconnection with `Last-Event-ID` (see
  [API reference: upgrade stream](api.md#upgrade-stream-session-capture)).

## Request logs and metrics

`serve` gives every request an `X-Request-ID` response header (a random value;
a client-supplied header is ignored) and writes one JSON access line to stderr
with the request ID, method, route pattern, network, status and duration. The
line never contains the query string (cursors can appear there) or a request
body. Requests rejected before routing (unknown network, rate limit, wrong
method) log the route `unmatched`. Requests answered before a network was
chosen (a missing or unknown `network`, a preflight, a wrong method) log the
network `none`.

`--metrics` (off by default) serves request counts by route, network and
status, and a latency histogram per route and network with fixed buckets
(5 ms to 10 s), at `/metrics` in Prometheus text format. Routes are patterns
such as `GET /v1/contracts/{id}`, and `network` is a served network's name or
`none`, never text a client sent, so the label set stays bounded. With
multi-network serve, one dashboard per network is a `network="mainnet"`
selector. `/metrics` is not rate limited and has no authentication: bind it
to a private address or keep it behind your proxy.

### Upgrade stream caps

Each `GET /v1/events/upgrades` stream holds a goroutine and polls the database every five seconds, so `serve` caps them. `--max-streams` (default 1000) limits the open streams in the whole process and `--max-streams-per-ip` (default 20) limits them per peer IP; `0` turns a cap off. A request over a cap gets `429` with the standard `rate_limited` error and `Retry-After: 5`. With `--metrics`, `soroindex_open_streams` reports how many are open. When `serve` receives its stop signal it tells every open stream to end, so it exits within the 10 second shutdown timeout instead of waiting for the streams. The flags can come from the environment (`SEP47IDX_MAX_STREAMS`, `SEP47IDX_MAX_STREAMS_PER_IP`) or the `--config` file.

### Rate limits per network

`--rate-limit` sets requests per minute per peer IP for every network a
`serve` process answers. `--network-rate-limit mainnet=60,testnet=600`
overrides it for the networks it names; a served network it does not name
keeps `--rate-limit`, and `0` turns limiting off for that network. Each
network keeps its own per-IP window, so a client using its testnet budget
does not spend its mainnet one. The `RateLimit-*` headers report the limit of
the network that answered. Like every flag it can come from the environment
(`SEP47IDX_NETWORK_RATE_LIMIT`) or the `--config` file:

```json
{
  "rate-limit": 600,
  "network-rate-limit": "mainnet=60"
}
```

A network named there that the process does not serve, or a negative limit,
stops `serve` at startup.

Captured from the fixture server in the test suite on 22 December 2026, not
from a testnet run: two networks served, `--network-rate-limit mainnet=1`, one
request each to testnet and mainnet, a second mainnet request, and one without
`network`. The `le` buckets between 0.005 and +Inf are trimmed:

```text
{"level":"INFO","msg":"request","request_id":"e88569073c8a6eb1","method":"GET","route":"GET /v1/stats","network":"testnet","status":200,"duration_ms":2.037}
{"level":"INFO","msg":"request","request_id":"167c2f5f1174ecd6","method":"GET","route":"unmatched","network":"mainnet","status":429,"duration_ms":0}
{"level":"INFO","msg":"request","request_id":"f31e461e2847c0ed","method":"GET","route":"unmatched","network":"none","status":400,"duration_ms":0}
# TYPE soroindex_http_requests_total counter
soroindex_http_requests_total{route="GET /v1/stats",network="mainnet",code="200"} 1
soroindex_http_requests_total{route="GET /v1/stats",network="testnet",code="200"} 1
soroindex_http_requests_total{route="unmatched",network="mainnet",code="429"} 1
soroindex_http_requests_total{route="unmatched",network="none",code="400"} 1
# TYPE soroindex_http_request_duration_seconds histogram
soroindex_http_request_duration_seconds_bucket{route="GET /v1/stats",network="mainnet",le="0.005"} 1
...
soroindex_http_request_duration_seconds_bucket{route="GET /v1/stats",network="mainnet",le="+Inf"} 1
soroindex_http_request_duration_seconds_sum{route="GET /v1/stats",network="mainnet"} 0.0020204
soroindex_http_request_duration_seconds_count{route="GET /v1/stats",network="mainnet"} 1
...
```

## Docker validation

The local image `soroindex:stage-gh` was built on 9 October 2026. In this cloud
instance Docker needs the proxy hostname mapping and the proxy's trusted CA bundle.
The build uses the standard `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` build args,
and an optional BuildKit secret named `ca-certificates`. The CA mount is temporary;
TLS and Go module checksum verification remain enabled. Ordinary Internet builds
can omit that secret. Do not copy proxy credentials into a Dockerfile or image.

The database bind mount must be readable by UID 65532. The following command was
run with the seeded database and its WAL/SHM files present in that directory:

```text
$ docker image inspect --format 'user={{.Config.User}} image={{.Id}}' soroindex:stage-gh
user=65532:65532 image=sha256:f3f6c8233bbfa3ea50456aff668ff824412c8a25d17e280259df77d739eb5ae3
$ docker run --rm --read-only soroindex:stage-gh version
sep47idx dev (go1.27.2, linux/amd64)
$ docker run --rm --read-only --mount type=bind,src=/workspace/scratch/stage-g,dst=/data,readonly soroindex:stage-gh stats --db /data/testnet.db --json
...
  "total_contracts": 200,
  "last_ledger": 5097816,
...
```

A container API run also returned the stored statistics and a fresh RPC health
response. It used a read-only root filesystem, a read-only database mount and the
cloud proxy CA mounted read-only. SIGTERM completed with exit 0. The extracted
binary was reported by `file` as statically linked. These are local validations;
no hosted deployment or image publication is claimed.

For a database that is actively being synced, retain the SQLite WAL/SHM files
alongside the database. A frozen copy should be checkpointed before distribution.
Avoid mounting only the main `.db` file while its writer is active.

### Image size (9 November 2026)

The image was rebuilt from `main` (`3abe5a3` plus documentation commits) with
`VERSION=v0.1.0`. The proxy CA was passed as the `ca-certificates` build secret
and the proxy settings as build args, as described above:

```text
$ docker run --rm --read-only soroindex:check version
sep47idx v0.1.0 (go1.27.3, linux/amd64)
$ docker image inspect soroindex:check --format 'image size: {{.Size}} bytes, user {{.Config.User}}'
image size: 27772533 bytes, user 65532:65532
$ docker inspect soroindex:check --format 'env={{.Config.Env}}'
env=[PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt]
```

That is 27,772,533 bytes, about 26.5 MiB. Outside `/app/licenses`, the image
holds only `/app/sep47idx` and an empty `/app/data`. It contains no database,
no proxy settings and no CA bundle; `docker history` shows neither.

## Multi-architecture images

The `Dockerfile` builds for `linux/amd64` and `linux/arm64`. The build stage runs
on the build host and cross-compiles the static binary with `GOOS`/`GOARCH` from
BuildKit's `TARGETOS`/`TARGETARCH`, so arm64 does not compile under emulation.
Both pinned base images (`golang:1.27.5-bookworm` and distroless
`static-debian13:nonroot`) are digests of OCI image indexes. The Go index's
manifest list, read from the registry on 19 December 2026, and the runtime's, read on
24 November 2026, both included `linux/amd64` and `linux/arm64`.

`scripts/smoke-image.sh IMAGE linux/arm64` checks one loaded platform: the image
reports that OS and architecture and the user `65532:65532`, `version` names the
platform, an empty index is created through a writable mount with
`sync --recompute` (no RPC), and `stats --json` then reads it with a read-only
root filesystem and a read-only database mount.

The release workflow runs it for both platforms before it pushes anything. It
then builds one index for both platforms, pushes it, checks that the index lists
both, and records `ghcr.io/<owner>/soroindex@sha256:...` in the job summary and
the `image-digest-<tag>` artifact. Local builds need `docker buildx` and, for
arm64 on an amd64 host, QEMU binfmt support.

Status: the smoke script and the workflow are written but no multi-arch image has
been built or pushed from this change; the first run of the release workflow is
the test. No digest is claimed here.

## Published images

`.github/workflows/release.yml` builds and pushes `ghcr.io/soroban-cii/soroindex:<tag>`:

- A GHCR write preflight runs before the archive builds. It requests an empty
  upload using the workflow token and cancels it; it does not push an image tag.
  If it fails, check that the workflow grants `packages: write` and that the
  package allows this repository's GitHub Actions workflow to write.
- Pushing a `vN.N.N` tag builds the archives and the multi-arch image, creates a **draft**
  GitHub release for a maintainer to review, and pushes the image.
- For a release that already exists, such as v0.1.0, run it from
  **Actions → release → Run workflow** with the tag. It never replaces published
  assets. It reports whether the rebuilt archives match the published
  `SHA256SUMS`, then pushes the image only if **publish** is ticked (unticked, it
  builds and smoke-tests both platforms and publishes nothing). v0.1.0's archives were built before the
  tag existed, so Go stamped them with a pseudo-version
  (`v0.0.0-20261109093629-3abe5a30038d`), and a rebuild at the tag cannot match
  them byte for byte. `sep47idx version` reports `v0.1.0` in both.

### Reproducible release builds

Every release run builds the archives twice, in two jobs (`build-a` and
`build-b`) on fresh runners with no Go build cache, from the same tag. The
`reproducible` job runs `scripts/compare-release.sh` on the two results and
fails unless their `SHA256SUMS` are identical. On a mismatch it prints each
differing file and the `go version -m` difference of the `sep47idx` binary in
each differing archive. The draft release and the image are only made after
that job passes, and the published archives are `build-a`'s.

To reproduce a release yourself, check out the tag (a detached checkout of
the tag, not a branch, so Go stamps the tag's version) with a clean tree, and
build with the Go version in `go.mod`'s `toolchain` line:

```sh
git clone https://github.com/Soroban-CII/soroindex && cd soroindex
git checkout vX.Y.Z
GOTOOLCHAIN=local ./scripts/build-release.sh vX.Y.Z   # needs go1.27.5 and python3
curl -fsSLO https://github.com/Soroban-CII/soroindex/releases/download/vX.Y.Z/SHA256SUMS
mkdir -p published && mv SHA256SUMS published/
./scripts/compare-release.sh published dist/vX.Y.Z
```

`compare-release.sh` only needs a directory with a `SHA256SUMS` file on one
side, so this compares your build with the published checksums; it extracts
archives for the `go version -m` difference only when both sides have them.
A tree with uncommitted changes records `"source_tree_dirty": true` in
`BUILD.json` and does not match. Releases made before this check (v0.1.0)
cannot be reproduced, as explained above.

A new GHCR package starts private. To allow the release workflow to push:

1. Keep `packages: write` in the workflow's release and preflight job
   permissions.
2. In the container package's **Package settings → Manage Actions access**,
   add this repository and grant it write access. Repeat this if the package
   uses granular permissions rather than inheriting repository access.
3. Check that the organization permits GitHub Actions to create and publish
   packages. The preflight reports a failure before archive builds if the
   registry refuses the write scope.

Make the package public in its settings only if public image pulls are
intended. Visibility does not grant the workflow write permission. See
[GitHub's package access control documentation](https://docs.github.com/en/packages/learn-github-packages/configuring-a-packages-access-control-and-visibility#ensuring-workflow-access-to-your-package).

## Docker Compose deployment

A multi-container deployment stack is defined in `compose.yaml` to orchestrate background synchronization (`sync --follow`) alongside the read-only HTTP API server (`serve`) over a shared persistent volume.

### Security and Architecture

- **Shared Volume:** Both containers coordinate over the `soroindex-data` volume mounted at `/app/data`.
- **Read-Only API Mount:** The `serve` API container mounts the data volume as read-only (`/app/data:ro`), preventing any state modification by the API process. It reads the `-wal` and `-shm` files the running `sync` container keeps beside the database; see [Read-only database access](#read-only-database-access) for why this needs `sync` running and how `--wait-for-db 30s` covers its start.
- **Read-Only Root Filesystems:** Both containers run with `read_only: true` on their root filesystems and drop privileges to UID `65532:65532`.
- **Health Checks & Startup Order:** 
  - `sync` performs periodic health checks using `sep47idx stats`.
  - `serve` performs HTTP health probes against `/v1/health` via `sep47idx health`.
  - Startup order is coordinated via Docker Compose dependencies (`depends_on: sync: condition: service_healthy`) and `--wait-for-db 30s` to cleanly handle empty initial index states without crashing.
- **Restart Policies:** Both services declare `restart: unless-stopped`.

### Starting the stack

```sh
docker compose up -d
```

Check logs and health status:

```sh
docker compose ps
docker compose logs -f
```

Query the API once healthy:

```sh
curl http://127.0.0.1:8080/v1/health
curl http://127.0.0.1:8080/v1/stats
```
