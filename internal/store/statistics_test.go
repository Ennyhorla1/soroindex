package store

import (
	"context"
	"testing"
)

func TestStatsOldestQueuedWasmLedger(t *testing.T) {
	tests := []struct {
		name string
		rows []struct {
			hash, firstFailedAt string
			ledger              any
		}
		wantCount  int
		wantLedger *uint32
	}{
		{name: "empty queue", wantCount: 0},
		{
			name: "lowest ledger is the oldest by chain order",
			rows: []struct {
				hash, firstFailedAt string
				ledger              any
			}{
				{hash: "aa", firstFailedAt: "2026-01-01T00:01:00Z", ledger: int64(41)},
				{hash: "bb", firstFailedAt: "2026-01-01T00:00:00Z", ledger: int64(52)},
			},
			wantCount:  2,
			wantLedger: ptr32(41),
		},
		{
			name: "any unknown ledger prevents claiming the oldest",
			rows: []struct {
				hash, firstFailedAt string
				ledger              any
			}{
				{hash: "aa", firstFailedAt: "2026-01-01T00:00:00Z", ledger: nil},
				{hash: "bb", firstFailedAt: "2026-01-01T00:01:00Z", ledger: int64(52)},
			},
			wantCount: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := openTest(t)
			ctx := context.Background()
			for _, row := range tt.rows {
				_, err := s.DB.ExecContext(ctx, `INSERT INTO wasm_fetch_queue
					(hash, first_failed_at, first_failed_ledger, attempt_count, next_retry_at, last_error)
					VALUES (?, ?, ?, 1, ?, ?)`,
					row.hash, row.firstFailedAt, row.ledger, "2026-01-01T00:02:00Z", "timeout")
				if err != nil {
					t.Fatal(err)
				}
			}
			got, err := s.Stats(ctx, "testnet", fixtureRulesets)
			if err != nil {
				t.Fatal(err)
			}
			if got.QueuedWasmFetches != tt.wantCount {
				t.Fatalf("queued fetches = %d, want %d", got.QueuedWasmFetches, tt.wantCount)
			}
			if tt.wantLedger == nil {
				if got.OldestQueuedWasmLedger != nil {
					t.Fatalf("oldest ledger = %d, want null", *got.OldestQueuedWasmLedger)
				}
			} else if got.OldestQueuedWasmLedger == nil || *got.OldestQueuedWasmLedger != *tt.wantLedger {
				t.Fatalf("oldest ledger = %v, want %d", got.OldestQueuedWasmLedger, *tt.wantLedger)
			}
		})
	}
}
