package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"github.com/stellar/go-stellar-sdk/xdr"
)

// BenchmarkSeedThroughput measures seed write throughput through the fake
// RPC, with no artificial latency, so the cost is dominated by SQLite
// writes. It seeds N contracts over `distinct` distinct Wasm hashes and
// reports contracts/second. Prepared statements (issue #316) reuse insert
// statements once per transaction instead of preparing once per row.
//
// Run: go test -run '^$' -bench BenchmarkSeedThroughput -benchtime=3x ./internal/ingest/
func BenchmarkSeedThroughput(b *testing.B) {
	const (
		n        = 10_000 // contracts to seed
		distinct = 500    // distinct Wasm hashes
	)
	base, _ := wasmFixture(b, "token_full_sep.wasm")
	f := &entryRPC{t: b, latest: 5000, code: map[string][]byte{}, data: map[string]xdr.ContractDataEntry{},
		lastMod: map[string]uint32{}, expired: map[string]bool{}}
	var hashes []string
	for i := 0; i < distinct; i++ {
		code := paddedWasm(base, i)
		sum := sha256.Sum256(code)
		h := hex.EncodeToString(sum[:])
		f.code[h] = code
		hashes = append(hashes, h)
	}
	var csv strings.Builder
	csv.WriteString("contract_id\n")
	for i := 0; i < n; i++ {
		id := benchCID(i)
		k, err := InstanceKey(id)
		if err != nil {
			b.Fatal(err)
		}
		h := hashes[i%distinct]
		cd := instanceEntry(b, execWasm(h), nil)
		cd.Contract = contractAddr(b, id)
		f.data[k] = cd
		f.lastMod[k] = uint32(100 + i)
		fmt.Fprintf(&csv, "%s\n", id)
	}

	b.ResetTimer()
	var st SeedStats
	for range b.N {
		ix, s := newIndexer(b, f)
		ctx := context.Background()
		var err error
		st, err = ix.Seed(ctx, SeedFileSource{R: strings.NewReader(csv.String())})
		if err != nil || st.Seeded != n {
			_ = s.Close()
			b.Fatalf("%+v %v", st, err)
		}
		_ = s.Close()
	}
	b.ReportMetric(float64(n)/b.Elapsed().Seconds(), "contracts/s")
	b.ReportMetric(float64(st.WasmFetched), "wasm-fetched/op")
}
