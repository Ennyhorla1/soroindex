#!/usr/bin/env bash
# Builds (or reuses) the synthetic benchmark database, serves it with
# `sep47idx serve`, and runs the load generator against it. `make loadtest`
# calls this. Settings come from the environment:
#
#   LOADTEST_DB        fixture path (default: ./data/loadtest-1m.db, kept between runs)
#   LOADTEST_HASHES    declaring Wasm hashes; claims are 10x this (default 100000 = 1M claims)
#   LOADTEST_CONTRACTS contracts in the fixture (default 100000)
#   LOADTEST_ADDR      server address (default 127.0.0.1:18080)
#   LOADTEST_ARGS      extra flags for scripts/loadtest, e.g. "-duration 60s -concurrency 16"
#   LOADTEST_HARDWARE  text describing this machine, copied into the report
set -euo pipefail
cd "$(dirname "$0")/../.."

db="${LOADTEST_DB:-./data/loadtest-1m.db}"
addr="${LOADTEST_ADDR:-127.0.0.1:18080}"
mkdir -p "$(dirname "$db")" bin

if [ ! -s "$db" ]; then
  echo "loadtest: building the fixture at $db (the first run only)" >&2
  # Any benchmark in the suite builds and keeps the fixture; a cheap one is enough.
  SEP47IDX_BENCH_DB="$db" \
  SEP47IDX_BENCH_HASHES="${LOADTEST_HASHES:-100000}" \
  SEP47IDX_BENCH_CONTRACTS="${LOADTEST_CONTRACTS:-100000}" \
    go test ./internal/store -run '^$' -bench '^BenchmarkAPIQueries$/^wasm$/' -benchtime=1x -count=1 -timeout 3h >&2
fi

go build -o bin/sep47idx ./cmd/sep47idx
go build -o bin/loadtest ./scripts/loadtest

./bin/sep47idx serve --network testnet --db "$db" --addr "$addr" >bin/loadtest-server.log 2>&1 &
server=$!
trap 'kill "$server" 2>/dev/null || true' EXIT
for _ in $(seq 1 60); do
  if curl -fsS "http://$addr/v1/health" >/dev/null 2>&1; then break; fi
  sleep 1
done
curl -fsS "http://$addr/v1/health" >/dev/null || { echo "loadtest: the server did not come up; see bin/loadtest-server.log" >&2; exit 2; }

# shellcheck disable=SC2086
./bin/loadtest -url "http://$addr" -targets scripts/loadtest/targets.json -hardware "${LOADTEST_HARDWARE:-}" ${LOADTEST_ARGS:-}
