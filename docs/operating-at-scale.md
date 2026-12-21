# Operating at scale

What a full mainnet index costs in time, disk, memory, RPC requests and bandwidth, so you can size a machine and an RPC plan before you start. It covers seeding, following, catching up, backups and API load, and ends with the advice that follows from the numbers.

Every number on this page comes from a run on 19 December 2026 listed under [how these numbers were measured](#how-these-numbers-were-measured). Mainnet grows every day, and providers differ: re-measure with your own hardware and provider before you commit to a plan.

## At a glance

| Task | Wall time | RPC requests | Received from RPC | Peak memory | Disk |
| --- | --- | --- | --- | --- | --- |
| List every mainnet contract from the history archive | 15 min 46 s | none (5.02 GB from the archive) | none | 301 MB | 23.8 MB CSV |
| Seed all 179,144 contracts into a new database | 2 min 27 s | 1,786 | 81.4 MB | 102 MB | 116.8 MB database |
| Follow mainnet, first 31 minutes | live, lag 0 to 1 ledger | 1,308 | 429.7 MB | 78 MB | +8 KiB (and 4.1 MB of WAL) |
| Catch up a 100-ledger gap | 11.0 s | 5 | 28.2 MB | 702 MB | 0.26 MB new database |
| Back up the seeded database | 0.79 s | none | none | 30 MB | 110.7 MB snapshot |
| `maintenance` on the snapshot | 0.92 s | none | none | 26 MB | 110.8 MB after |

"Received" is the HTTP body size on the wire, which the providers compressed; the client decodes more than that. Peak memory is the maximum resident set size.

## How these numbers were measured

| Item | Value |
| --- | --- |
| Machine | Apple M4, 10 cores, 24 GiB RAM, internal SSD, macOS 26.2, consumer broadband |
| Binary | `sep47idx` built from commit `120b05c` with Go 1.27.4 (darwin/arm64), default limits and `--rpc-concurrency 4` |
| RPC | `https://soroban-rpc.mainnet.stellar.gateway.fm` for the seed and the follow; `https://mainnet.sorobanrpc.com` for the catch-up and the re-seed, because gateway.fm refuses 200-ledger pages (see [catching up](#catching-up-after-downtime)) |
| Requests and bytes | [`scripts/rpccount`](https://github.com/Soroban-CII/soroindex/tree/main/scripts/rpccount) in front of the RPC, counting every request by method |
| Time and memory | `/usr/bin/time -l` (wall time and maximum resident set size); during the follow, `ps -o rss=` every 5 minutes |
| API load | ApacheBench 2.3 (`ab -k`) on the same machine as `serve` |
| Date | 19 December 2026, 16:05 to 16:57 UTC |

The commands are shown in each section as they were run. `--rpc-url http://127.0.0.1:854N` is `rpccount`, forwarding to the provider named for that run; give your provider's URL instead. Each `rpccount` ran as `go run ./scripts/rpccount -listen 127.0.0.1:854N -upstream <provider> -out <file>.json`.

## The census population

A full index starts from every contract instance on the network. [`scripts/hubble-export.sql`](https://github.com/Soroban-CII/soroindex/blob/main/scripts/hubble-export.sql) gets the list from BigQuery, which needs a Google Cloud account. [`scripts/archivecensus`](https://github.com/Soroban-CII/soroindex/tree/main/scripts/archivecensus) gets it from Stellar's public history archive instead, with no account: it reads the latest checkpoint's live bucket list and hot archive, checks each bucket's SHA-256, and keeps the newest record of each persistent contract-instance key. Its CSV is a valid seed.

```text
$ go run ./scripts/archivecensus -network mainnet -out mainnet-contracts.csv
{
  "archive": "https://history.stellar.org/prd/core-live/core_live_001",
  "checkpoint_ledger": 66080959,
  "live_buckets": 21,
  "hot_archive_buckets": 21,
  "compressed_bytes": 5024239589,
  "uncompressed_bytes": 15634241104,
  "records": 132437009,
  "contracts": 179144,
  "live": 72305,
  "archived": 106839,
  "by_kind": {
    "sac": 4249,
    "wasm": 174895
  },
  "distinct_wasm_hashes": 4754,
  "elapsed": "15m46s"
}
```

It downloaded 5.02 GB, decompressed 15.6 GB, read 132 million records and peaked at 301 MB. The network, not the CPU, set the time: it used 142 s of CPU (user plus system) in 15 min 46 s. 106,839 of the 179,144 instances (60%) were archived, which matters below. The [adoption report](adoption.md) of 7 October 2026 counted 156,173 contracts from Hubble.

## Seeding

```text
$ sep47idx sync --network mainnet --rpc-url http://127.0.0.1:8546 --db mainnet.db --seed mainnet-contracts.csv
seeded 179144 of 179144 contracts (0 not found, 107343 archived, 0 hash hints differed); fetched 4754 wasm; last_ledger 66081204
```

| Measure | Value |
| --- | --- |
| Wall time | 146.6 s (2 min 27 s), 40.9 s of CPU |
| RPC requests | 1,786: 1,785 `getLedgerEntries`, 1 `getNetwork`; all HTTP 200 |
| Sent / received | 12.4 MB / 81.4 MB |
| Peak memory | 101.9 MB |
| Database | 116.8 MB, schema version 8 |

The seed read the 179,144 instances in 896 batches of up to 200 keys, then fetched the code of all 4,754 distinct Wasm hashes. The provider returned archived entries, so every contract was found, and 107,343 were stored as archived with their last known data. Per contract the seed cost about 0.01 requests and 0.65 KB of disk.

`stats` on the result:

```text
$ sep47idx stats --network mainnet --db mainnet.db
mainnet: last indexed ledger 66081204; 179144 stored contracts, 107343 archived
Live: 71233 Wasm, 0 Wasm references (0 unresolved), 568 SAC (protocol)
Declared: 23/71073 measured contracts, 11/1757 used hashes
Undeclared SEP-41 gap (inferred, sep41-v0.5.2): 1890 contracts, 75 hashes
Anomalies: map[]
Limits (recorded by the last sync): wasm 1MiB, section 256KiB, sections 10000, xdr depth 500, xdr base64 64MiB
```

Seeding a database that already holds a seed is not a way to move it forward. The same list seeded again into a copy of the database took 222.6 s through `mainnet.sorobanrpc.com`, which answered 76 of its 973 requests with HTTP 429 (the client retried them all), refreshed every contract, and left `last_ledger` at 66081204.

## Following

```text
$ sep47idx sync --network mainnet --rpc-url http://127.0.0.1:8547 --db mainnet.db --follow
```

`--follow` polls every 5 seconds (`--interval`). Started right after the seed, it caught up the 37 ledgers that closed during the seed in its first poll, and has stayed at the tip since. The first 31 minutes of the run, from 16:26:11 to 16:57:11 UTC:

| Measure | Value |
| --- | --- |
| Ledgers indexed | 407: the 37 that closed during the seed, in one batch of 6.5 s, then 370 more as they closed, one every 5.0 s |
| Lag | 0 at every logged batch; 0 or 1 ledger in each of the 5-minute samples after the first |
| Batches | 281; p50 547 ms, p95 1,390 ms, max 6,455 ms (the first) |
| RPC requests | 1,308: 794 `getLedgers`, 513 `getLatestLedger`, 1 `getNetwork`; all HTTP 200, no retries |
| Sent / received | 0.11 MB / 429.7 MB |
| Memory | 30 MB at start, 66 to 78 MB in every later sample |
| Database | main file +8 KiB; the WAL held 4.1 MB not yet checkpointed |

That is 2,532 requests and 832 MB received an hour. Almost all of the bandwidth is ledger metadata: a 10-ledger `getLedgers` page from ledger 66081000 was 12.1 MB uncompressed. Each poll costs one `getLatestLedger` and, when a ledger has closed, one or two `getLedgers`.

## Catching up after downtime

When `sync` restarts behind the tip, it pages through the gap with `getLedgers`, 200 ledgers per call. On mainnet that page is too big:

- `getLedgers` with a 200-ledger page answered HTTP 503 on gateway.fm, six times in a row, and `sync` exited 1. A 50-ledger page from the same ledger returned 85.8 MB with HTTP 200.
- `mainnet.sorobanrpc.com` and `rpc.lightsail.network` started answering the same 200-ledger page with HTTP 200. Through `mainnet.sorobanrpc.com`, the decoded body was over the client's 256 MiB response cap, so `sync` stopped with `rpc response too large: over 268435456 bytes`. The cap (`rpc.DefaultMaxResponseBytes`) has no flag.

```text
$ sep47idx sync --network mainnet --rpc-url http://127.0.0.1:8548 --db replay.db --start-ledger 66080484 --stop-ledger 66081203
sep47idx sync: getLedgers from 66080484: getLedgers: rpc response too large: over 268435456 bytes
```

A smaller gap works, because the RPC returns only the ledgers that exist. A 100-ledger gap on a new database caught up in one batch of 9.6 s:

| Measure | Value |
| --- | --- |
| Range | 66081190 to 66081289 (`--start-ledger`, `--stop-ledger`) |
| Wall time | 11.0 s |
| RPC requests | 5: 1 `getNetwork`, 1 `getLatestLedger`, 2 `getLedgers`, 1 `getLedgerEntries` |
| Received | 28.2 MB |
| Peak memory | 702 MB |

The batch is held and decoded in memory, so memory grows with the gap: 702 MB for 100 ledgers, against 30 to 80 MB while following.

## Backups and maintenance

```text
$ sep47idx backup --network mainnet --db mainnet.db --out mainnet-backup.db
backup written to mainnet-backup.db (schema_version=8, last_ledger=66081204, elapsed=776ms)
```

The snapshot of the seeded database took 0.79 s and 30 MB of memory, and is 110.7 MB, 6.1 MB smaller than the live file because `VACUUM INTO` writes it compacted. `maintenance` on a copy of the snapshot took 0.92 s and 26 MB; `ANALYZE` took 117 ms, and the file grew by 36 KiB of statistics.

A backup restores the index only as far as `sync` can then catch up. With the page size above, a backup 200 or more ledgers old cannot be caught up on mainnet; see the advice below.

## API load

`serve` opened a copy of the seeded database (`mainnet-backup.db`) read-only, and ApacheBench ran on the same machine with keep-alive. Latency is in milliseconds.

| Endpoint | Clients | Requests | Requests/s | p50 | p95 | p99 | Errors |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `/v1/contracts/{id}` | 1 | 2,000 | 1,158 | 1 | 2 | 2 | 0 |
| `/v1/contracts/{id}` | 16 | 4,000 | 1,435 | 9 | 27 | 44 | 0 |
| `/v1/contracts?implements=41&tier=inferred` | 1 | 2,000 | 214 | 5 | 5 | 7 | 0 |
| `/v1/contracts?implements=41&tier=inferred` | 16 | 4,000 | 175 | 90 | 106 | 117 | 0 |
| `/v1/contracts?implements=41&tier=declared` | 1 | 2,000 | 13.5 | 71 | 92 | 115 | 0 |
| `/v1/contracts?implements=41&tier=declared` | 16 | 4,000 | 26.1 | 561 | 997 | 1,225 | 0 |
| `/v1/seps` | 1 | 2,000 | 26.0 | 35 | 58 | 72 | 0 |
| `/v1/seps` | 16 | 4,000 | 44.3 | 356 | 437 | 510 | 0 |
| `/v1/wasm/{hash}` (139,935 contracts run it) | 1 | 2,000 | 11.0 | 84 | 122 | 152 | 0 |
| `/v1/wasm/{hash}` (same) | 16 | 4,000 | 13.2 | 1,204 | 1,323 | 1,471 | 0 |
| `/v1/stats` | 1 | 30 | 1.1 | 863 | 1,266 | 1,282 | 0 |
| `/v1/stats` | 16 | 64 | 1.1 | 15,001 | 15,002 | 15,003 | 63 |

The contract was `CCRTH4IJKVIBU6VQLRHFKDQYWXBEBJJXKDFNWVETLKUJJ7U62HBAZOIH`; the hash was `07097f83dae3b746db7dba3263d9cc334efb88a9a7d5450fb96ca19f33d284b0`, the most-run Wasm on mainnet. Under 16 clients, 63 of the 64 `/v1/stats` requests ended with HTTP 500 after 15 s; the other endpoints returned no error. `serve` grew from 24 MB to 212 MB over the run.

```sh
ab -k -n 4000 -c 16 'http://127.0.0.1:18081/v1/contracts?implements=41&tier=inferred'
```

## Advice

Each point follows from a number above.

- **Memory.** Size for catching up, not for following: a 100-ledger catch-up peaked at 702 MB, following stayed under 78 MB, and `serve` reached 212 MB under load. 2 GB covers `sync` and `serve` together with room to spare.
- **Disk.** The seeded mainnet database is 117 MB. Keep three times that free for a backup and a fresh seed side by side, plus what following adds (8 KiB and 4.1 MB of WAL in the first 31 minutes).
- **RPC plan.** A full seed is 1,786 requests and 81 MB; following measured 2,532 requests and 832 MB an hour, almost all of it ledger metadata. Pick a provider that serves large `getLedgers` pages: gateway.fm answered 503 to a 200-ledger page.
- **Keep sync running.** Run it under a supervisor that restarts it (the [systemd unit](self-hosting.md#systemd-units) has `Restart=on-failure`). A gap of 200 or more ledgers needs a full 200-ledger page, which was over the cap; a 100-ledger gap caught up in 11 s. At 5.0 s a ledger, 100 ledgers is about 8 minutes of downtime.
- **After a long gap,** seed a new database from a fresh census list and follow from there; it took 2 min 27 s. Seeding the old file again does not move its `last_ledger`. Keep the old file: it holds the version history before the gap.
- **Backups** are cheap (under a second, 111 MB), so take them often, but treat them as history, not as a fast restore: an old backup has the same gap problem.
- **API.** Detail lookups and the inferred list are cheap. `/v1/stats` costs about 0.9 s a request and failed under 16 concurrent clients, and `/v1/wasm/{hash}` for a factory hash about 85 ms. Cache them for a minute at a reverse proxy, or set `--rate-limit`, before you expose `serve` publicly.
- **Re-measure** when mainnet grows: seed time and size scale with the number of contracts, and catch-up memory with ledger size.

See also [self-hosting](self-hosting.md) for the setup itself and the [sync benchmark](sync-benchmark.md) for CPU profiles of ledger processing.
