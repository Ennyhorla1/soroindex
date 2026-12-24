package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/rpc"
	"github.com/Soroban-CII/soroindex/internal/store"
)

// TestSyncRecomputeRefetchUsesTheRPC: `sync --recompute --refetch-functions`
// re-fetches Wasm analyzed before migration 0002 (a spec, no
// functions_json), so it must open the RPC client that recompute alone does
// not need, and ask the node for the code.
func TestSyncRecomputeRefetchUsesTheRPC(t *testing.T) {
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "testnet.db")
	s, err := store.Open(ctx, db, store.Options{Passphrase: config.Testnet.Passphrase})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.UpsertWasm(ctx, store.WasmRow{Hash: strings.Repeat("cd", 32), HasSpec: true, ParseStatus: "ok", ParserVersion: "1"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	var entryCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", 400)
			return
		}
		var result any
		switch req.Method {
		case "getNetwork":
			result = rpc.Network{Passphrase: config.Testnet.Passphrase}
		case "getLatestLedger":
			result = rpc.LatestLedger{Sequence: 10}
		case "getLedgerEntries":
			entryCalls.Add(1)
			result = rpc.LedgerEntries{LatestLedger: 10} // the code entry is gone
		default:
			http.Error(w, "unknown method", 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Result  any             `json:"result"`
		}{"2.0", req.ID, result})
	}))
	t.Cleanup(srv.Close)

	var out, errb bytes.Buffer
	code := run([]string{"sync", "--db", db, "--rpc-url", srv.URL, "--recompute", "--refetch-functions"}, &out, &errb)
	if code != exitOK || entryCalls.Load() == 0 {
		t.Fatalf("exit %d, getLedgerEntries calls %d, stdout %q, stderr %q", code, entryCalls.Load(), out.String(), errb.String())
	}
}

// TestSyncRefetchFunctionsNeedsRecompute: --refetch-functions only changes
// what --recompute does, so alone it is a mistake, not a silent no-op.
func TestSyncRefetchFunctionsNeedsRecompute(t *testing.T) {
	var errb bytes.Buffer
	db := filepath.Join(t.TempDir(), "testnet.db")
	if code := run([]string{"sync", "--db", db, "--refetch-functions", "--json"}, &bytes.Buffer{}, &errb); code != exitError || !strings.Contains(errb.String(), "--refetch-functions needs --recompute") {
		t.Fatalf("exit %d, stderr %q", code, errb.String())
	}
}
