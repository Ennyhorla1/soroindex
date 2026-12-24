package sync

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Soroban-CII/soroindex/internal/ingest"
	"github.com/Soroban-CII/soroindex/internal/store"
)

// delayedSource adds a fixed round-trip time to every Fetch, standing in for
// an RPC call. Everything after the fetch (the commit into SQLite) is real.
type delayedSource struct {
	chunkSource
	rtt time.Duration
}

func (s *delayedSource) Fetch(ctx context.Context, from uint32) (ingest.Batch, error) {
	select {
	case <-time.After(s.rtt):
	case <-ctx.Done():
		return ingest.Batch{}, ctx.Err()
	}
	return s.chunkSource.Fetch(ctx, from)
}

// BenchmarkLoopOverlap syncs 2,000 ledgers in 200-ledger batches (the
// getLedgers maximum) with a 20 ms simulated fetch round trip, once with the
// next fetch overlapping the commit and once without:
//
//	go test ./internal/sync -run '^$' -bench BenchmarkLoopOverlap -benchtime 5x
func BenchmarkLoopOverlap(b *testing.B) {
	for _, mode := range []struct {
		name      string
		noOverlap bool
	}{{"overlap", false}, {"sequential", true}} {
		b.Run(mode.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				s, err := store.Open(context.Background(), filepath.Join(b.TempDir(), "bench.db"), store.Options{Passphrase: "test"})
				if err != nil {
					b.Fatal(err)
				}
				src := &delayedSource{chunkSource: chunkSource{latest: 2000, size: 200}, rtt: 20 * time.Millisecond}
				l := Loop{Store: s, Source: src, StartLedger: 1, Apply: writeFact, NoOverlap: mode.noOverlap}
				b.StartTimer()
				if err := l.Run(context.Background()); err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				_ = s.Close()
			}
			b.ReportMetric(float64(2000)*float64(b.N)/b.Elapsed().Seconds(), "ledgers/s")
		})
	}
}
