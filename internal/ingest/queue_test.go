package ingest

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

func TestWasmFetchQueueRecordsOriginatingLedger(t *testing.T) {
	t.Run("direct fetch failure records ledger", func(t *testing.T) {
		rpc := &errRPC{entryRPC: *newEntryRPC(t, 100, nil), err: errors.New("RPC unavailable")}
		ix, s := newIndexer(t, rpc)
		ctx := context.Background()
		tx, err := s.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		hash := codeHash(1)
		if _, err := ix.EnsureWasm(ctx, tx, []string{hash}, 42); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		assertQueuedLedger(t, s.DB, hash, 42)
	})

	t.Run("prefetched failure records ledger", func(t *testing.T) {
		ix, s := newIndexer(t, newEntryRPC(t, 100, nil))
		ctx := context.Background()
		tx, err := s.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		hash := codeHash(2)
		written, err := ix.writeCached(ctx, tx, hash, &prefetched{fetchErr: errors.New("RPC unavailable")}, 43)
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if written {
			_ = tx.Rollback()
			t.Fatal("failed fetch was written as Wasm")
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		assertQueuedLedger(t, s.DB, hash, 43)
	})

	t.Run("seed failure leaves ledger unknown", func(t *testing.T) {
		rpc := &errRPC{entryRPC: *newEntryRPC(t, 100, nil), err: errors.New("RPC unavailable")}
		ix, s := newIndexer(t, rpc)
		ctx := context.Background()
		tx, err := s.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		hash := codeHash(3)
		if _, err := ix.EnsureWasm(ctx, tx, []string{hash}, 0); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		var got sql.NullInt64
		if err := s.DB.QueryRowContext(ctx, `SELECT first_failed_ledger FROM wasm_fetch_queue WHERE hash = ?`, hash).Scan(&got); err != nil || got.Valid {
			t.Fatalf("seed queue ledger = %v, err %v; want null", got, err)
		}
	})
}

func assertQueuedLedger(t *testing.T, db *sql.DB, hash string, want int64) {
	t.Helper()
	var got sql.NullInt64
	if err := db.QueryRowContext(context.Background(), `SELECT first_failed_ledger FROM wasm_fetch_queue WHERE hash = ?`, hash).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !got.Valid || got.Int64 != want {
		t.Fatalf("queued ledger = %v, want %d", got, want)
	}
}
