package ingest

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Soroban-CII/soroindex/internal/store"
)

// TestRecomputeRefetchKeepsAnArchivedWasm: --refetch-functions on a Wasm whose
// code entry is gone (archived) must finish, keep the row, and leave its
// functions_json NULL, never block on its own write.
func TestRecomputeRefetchKeepsAnArchivedWasm(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	f := &entryRPC{t: t, latest: 100, code: map[string][]byte{}}
	ix, s := newIndexer(t, f)
	gone := strings.Repeat("ab", 32)
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.UpsertWasm(ctx, store.WasmRow{Hash: gone, HasSpec: true, ParseStatus: "ok", ParserVersion: "1"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := ix.Recompute(ctx, true); err != nil {
		t.Fatalf("recompute with refetch failed after %s: %v", time.Since(start).Round(time.Millisecond), err)
	}
	var hasSpec int
	var fn *string
	var status string
	if err := s.DB.QueryRow(`SELECT has_spec, functions_json, parse_status FROM wasm WHERE hash = ?`, gone).Scan(&hasSpec, &fn, &status); err != nil {
		t.Fatal(err)
	}
	if hasSpec != 1 || fn != nil {
		t.Fatalf("archived Wasm row changed: has_spec %d, functions_json %v, parse_status %s", hasSpec, fn, status)
	}
}
