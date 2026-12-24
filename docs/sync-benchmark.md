# Sync Throughput Benchmark

This document records the sync throughput benchmark results for the soroindex project.

## Benchmark Configuration

- **Command**: `go test -bench=BenchmarkSyncThroughput ./internal/ingest/ -benchtime=5s -benchmem`
- **Go version**: go1.27.4
- **OS/Arch**: linux/amd64
- **CPU**: Intel(R) Xeon(R) Platinum 8573C (2 CPUs)
- **Date**: 2026-11-21
- **Test corpus**: 2 recorded testnet ledgers (5062907, 5062908) from `internal/rpc/testdata/getLedgers.json`

## Results

| Metric | Value |
|--------|-------|
| Ledgers/second | 790.92 |
| Facts/second | 7,118.25 |
| Average time per batch | 2.53 ms |
| Memory per operation | 4,706,137 B/op |
| Allocations per operation | 34,814 allocs/op |

## Top 3 CPU Hotspots

Based on CPU profiling (`go tool pprof -text cpu.prof`):

1. **encoding/base64.(*decoder).Read** - 6.63% (1.58s cumulative, 21.82%)
   - Base64 decoding of ledger metadata XDR from RPC responses

2. **runtime.memmove** - 4.70%
   - Memory copying during XDR decoding

3. **encoding/base64.(*Encoding).Decode** - 3.59% (0.40s cumulative, 5.52%)
   - Base64 decoding of XDR data

4. **encoding/base64.(*Encoding).Encode** - 3.59% (0.27s cumulative, 3.73%)
   - Base64 encoding for RPC request/response

5. **github.com/stellar/go-stellar-sdk/xdr.(*ScVal).DecodeFrom** - 0.83% (2.14s cumulative, 29.56%)
   - XDR decoding of ScVal types (heavily used in ledger entry processing)

Note: The cumulative percentage for `(*ScVal).DecodeFrom` is 29.56%, making it the largest single contributor when considering the full call chain.

## Top 3 Memory Allocation Hotspots

Based on memory profiling (`go tool pprof -text -sample_index=alloc_space mem.prof`):

1. **bytes.growSlice** - 23.28% (591.05 MB)
   - Slice growth during XDR decoding

2. **encoding/base64.(*Encoding).EncodeToString** - 17.02% (432.10 MB)
   - Base64 encoding of XDR data

3. **github.com/stellar/go-stellar-sdk/xdr.(*ScMap).DecodeFrom** - 16.24% (412.30 MB flat, 26.99% cumulative)
   - Decoding of ScMap (key-value maps in contract events/storage)

4. **github.com/stellar/go-stellar-sdk/xdr.(*ScVec).DecodeFrom** - 12.41% (315.10 MB flat, 25.02% cumulative)
   - Decoding of ScVec (vectors/arrays in XDR)

5. **github.com/stellar/go-stellar-sdk/xdr.(*ContractEventV0).DecodeFrom** - 5.85% (148.56 MB flat, 12.12% cumulative)
   - Contract event decoding

## Observations

1. **Base64 encoding/decoding** dominates both CPU and memory profiles. This is expected as the RPC layer uses base64 for XDR transport.

2. **XDR decoding** (especially ScVal, ScMap, ScVec, ContractEvent) is the primary work in the hot path. This is the core of the indexer's job.

3. **Memory allocations** are high (~4.7 MB/op) due to the repeated decoding of large XDR structures. The benchmark only processes 2 ledgers per iteration, so this reflects the per-batch cost.

4. **SQLite operations** (modernc.org/sqlite) appear in both profiles but are not the primary bottleneck at this scale.

## Comparison with Production Requirements

Mainnet produces ~1 ledger every ~5 seconds. At 790 ledgers/s, the indexer can easily keep up with mainnet throughput even with a single CPU core. The current bottleneck is XDR/base64 processing, not database writes.

Measured mainnet figures for a whole index, including RPC requests and memory while following, are in [Operating at scale](operating-at-scale.md).

## Running the Benchmark

```bash
# Run benchmark with memory stats
go test -bench=BenchmarkSyncThroughput ./internal/ingest/ -benchtime=10s -benchmem

# Generate CPU profile
go test -bench=BenchmarkSyncThroughput ./internal/ingest/ -benchtime=10s -cpuprofile=cpu.prof

# Generate memory profile
go test -bench=BenchmarkSyncThroughput ./internal/ingest/ -benchtime=10s -memprofile=mem.prof

# Analyze profiles
go tool pprof -text cpu.prof
go tool pprof -text -sample_index=alloc_space mem.prof
```
## Seeding with RPC latency (issue #81)

`BenchmarkSeedRPCLatency` (`internal/ingest/prefetch_test.go`) seeds 2,000
contracts over 200 distinct Wasm hashes. It uses a fake RPC that adds a fixed
delay to every `getLedgerEntries` call. Every run makes the same 12 calls: 10
instance batches of 200 and 2 code fetches. Only overlap changes.

Measured on 23 November 2026 on an Apple M4 (10 cores), macOS, Go 1.27.4, with
`-benchtime 3x`. "main" is commit `314cd65` before this change. Its seed has no
pool, so it ran with the same helpers and no `Concurrency` setting.

| Fake RPC latency | main (`314cd65`) | `--rpc-concurrency 1` | 4 (default) | 8 |
| --- | --- | --- | --- | --- |
| 25 ms per call | 494 ms | 354 ms | 230 ms | 236 ms |
| 100 ms per call | 1,548 ms | 1,292 ms | 458 ms | 391 ms |

Even concurrency 1 beats main: the next batch is prepared while the previous
one commits. At 25 ms, the serial SQLite commit of each batch, not the RPC,
limits the speed-up. At 100 ms, the default pool is 3.4 times faster than main.

```sh
go test -run '^$' -bench BenchmarkSeedRPCLatency -benchtime 3x ./internal/ingest/
```

## Seed write throughput with prepared statements (issue #316)

`BenchmarkSeedThroughput` (`internal/ingest/seed_bench_test.go`) seeds 10,000
contracts over 500 distinct Wasm hashes through the fake RPC with no
artificial latency, so the cost is dominated by SQLite writes. Each batch of
200 contracts is one transaction; without prepared statements every insert is
parsed per row, with them once per transaction.

Measured on 2026-12-20 on linux/amd64 (2 CPUs), go1.27.5, with
`-benchtime 3x`:

| Configuration | Contracts/second | Wasm fetched |
| --- | --- | --- |
| Before (`exec` per row) | 1,247 | 500 |
| After (prepared per transaction) | 2,520 | 500 |

Prepared statements roughly double seed write throughput. Every write stays
idempotent (`ON CONFLICT ... DO UPDATE`), and the fault-injection and replay
tests still pass.

```sh
go test -run '^$' -bench BenchmarkSeedThroughput -benchtime=3x ./internal/ingest/
```

## SQLite pragmas (issue #267)

The writer connection's `cache_size`, `mmap_size`, `busy_timeout` and
`wal_autocheckpoint` are configurable (`--sqlite-cache-kib`,
`--sqlite-mmap-mib`, `--sqlite-busy-timeout`, `--sqlite-wal-autocheckpoint`,
or `SEP47IDX_SQLITE_*`). `BenchmarkSyncThroughput` reads the same variables, so
any setting can be measured without code changes.

Measured on 2026-12-23 on windows/amd64 (Intel i5-6300U, 4 logical CPUs,
16 GiB), go1.27.5, `-benchtime=3s`. The machine was shared with other builds
during the runs, so absolute numbers vary a lot between runs of the same
setting. Two runs per setting:

| Setting | cache (KiB) | mmap (MiB) | ledgers/s, run 1 | ledgers/s, run 2 |
| --- | --- | --- | --- | --- |
| A (default) | 2000 | off | 150.1 | 128.9 |
| B | 65536 | 256 | 11.2 | 37.7 |
| C | 16384 | off | 32.7 | not completed |

The order A > C > B is not credible as an effect of the settings: the
benchmark database is a few megabytes, so a larger cache or an mmap cannot cost
a factor of ten. It is load noise from the shared machine. What the numbers do
support is that **no tested setting beat the SQLite defaults**. The defaults
therefore stay at `cache_size` 2000 KiB and mmap off. The knobs exist for
operators with large indexes and RAM to spare; they should measure on their own
hardware.

```sh
SEP47IDX_SQLITE_CACHE_KIB=65536 SEP47IDX_SQLITE_MMAP_MIB=256 \
  go test -run '^$' -bench BenchmarkSyncThroughput -benchtime=3s ./internal/ingest/
```
## Overlapping the next fetch with the commit

`sync.Loop` starts fetching batch N+1 before it commits batch N, with exactly one batch in flight ahead (`Loop.NoOverlap` turns it off). The corpus benchmark above measures ledger decoding in `internal/ingest` and never runs the loop, so it cannot show this. `BenchmarkLoopOverlap` in `internal/sync` runs the real loop and a real SQLite commit over 2,000 ledgers in 200-ledger batches, with a fixed 20 ms sleep standing in for the RPC round trip. It is a model of the overlap, not a measurement against a live RPC node.

Command: `go test ./internal/sync -run '^$' -bench BenchmarkLoopOverlap -benchtime 5x -count=1`

Run on 2026-12-23, go1.27.5, windows/amd64, Intel Core i5-6300U (4 threads):

| Mode | Time per 2,000 ledgers | Ledgers/second |
|------|------------------------|----------------|
| `sequential` (before: fetch, commit, fetch, ...) | 274.97 ms | 7,273 |
| `overlap` (after) | 217.43 ms | 9,198 |

The gain is bounded by the shorter of the two steps per batch, so it grows with RPC latency and with commit time. Crash-resume is unchanged: `last_ledger` still moves only in the commit transaction, and a fetch that is still running or has finished when the run stops is discarded and never written.
