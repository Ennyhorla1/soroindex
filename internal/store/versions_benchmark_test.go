package store

import (
	"context"
	"encoding/binary"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/strkey"
)

// BenchmarkVersionReads measures the two contract_versions readers behind the
// upgrade stream (VersionChanges) and contract history (HistoryPage) on 100K
// contracts with two versions each. Every number in docs/query-plans.md's
// "contract_versions ranges" section comes from this benchmark:
//
//	go test ./internal/store -run '^$' -bench BenchmarkVersionReads -benchtime 200x
//
// Contract i has a closed version over ledgers 20i+1..20i+10 and a current one
// from 20i+11, so the newest ledger is 2,000,000 and a replay "since" a late
// ledger selects a small range of a large table.
func BenchmarkVersionReads(b *testing.B) {
	ctx := context.Background()
	db := filepath.Join(b.TempDir(), "versions.db")
	s, err := Open(ctx, db, Options{Passphrase: "benchmark"})
	if err != nil {
		b.Fatal(err)
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	cstmt, err := tx.PrepareContext(ctx, `INSERT INTO contracts (contract_id,kind,updated_ledger,archived) VALUES (?,'sac',100,0)`)
	if err != nil {
		b.Fatal(err)
	}
	vstmt, err := tx.PrepareContext(ctx, `INSERT INTO contract_versions (contract_id,from_ledger,to_ledger) VALUES (?,?,?)`)
	if err != nil {
		b.Fatal(err)
	}
	const contracts = 100000
	ids := make([]string, contracts)
	for i := range ids {
		var raw [32]byte
		binary.BigEndian.PutUint64(raw[:8], uint64(i))
		id, err := strkey.Encode(strkey.VersionByteContract, raw[:])
		if err != nil {
			b.Fatal(err)
		}
		ids[i] = id
		if _, err = cstmt.ExecContext(ctx, id); err != nil {
			b.Fatal(err)
		}
		if _, err = vstmt.ExecContext(ctx, id, 20*i+1, 20*i+10); err != nil {
			b.Fatal(err)
		}
		if _, err = vstmt.ExecContext(ctx, id, 20*i+11, nil); err != nil {
			b.Fatal(err)
		}
	}
	if err = tx.Commit(); err != nil {
		b.Fatal(err)
	}
	if err = s.SetState(ctx, KeyLastLedger, "2000000"); err != nil {
		b.Fatal(err)
	}
	if _, err = s.DB.ExecContext(ctx, `ANALYZE`); err != nil {
		b.Fatal(err)
	}
	if err = s.Close(); err != nil {
		b.Fatal(err)
	}
	ro, err := Open(ctx, db, Options{Passphrase: "benchmark", ReadOnly: true})
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = ro.Close() }()

	report := func(b *testing.B, d []time.Duration) {
		sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
		b.ReportMetric(float64(d[(len(d)-1)*50/100])/float64(time.Millisecond), "p50-ms")
		b.ReportMetric(float64(d[(len(d)-1)*95/100])/float64(time.Millisecond), "p95-ms")
	}
	b.Run("VersionChanges since a recent ledger", func(b *testing.B) {
		var d []time.Duration
		for b.Loop() {
			start := time.Now()
			got, err := ro.VersionChanges(ctx, 1999000, 100)
			d = append(d, time.Since(start))
			if err != nil || len(got) != 100 {
				b.Fatal(err, len(got))
			}
		}
		report(b, d)
	})
	b.Run("VersionChanges past the newest ledger", func(b *testing.B) {
		var d []time.Duration
		for b.Loop() {
			start := time.Now()
			got, err := ro.VersionChanges(ctx, 2000000, 100)
			d = append(d, time.Since(start))
			if err != nil || len(got) != 0 {
				b.Fatal(err, len(got))
			}
		}
		report(b, d)
	})
	b.Run("HistoryPage", func(b *testing.B) {
		var d []time.Duration
		i := 0
		for b.Loop() {
			id := ids[(i*7919)%contracts]
			i++
			start := time.Now()
			_, err := ro.HistoryPage(ctx, id, "benchmark", nil, 50, "")
			d = append(d, time.Since(start))
			if err != nil {
				b.Fatal(err)
			}
		}
		report(b, d)
	})
}
