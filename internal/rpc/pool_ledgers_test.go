package rpc

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestPoolLedgerMethodsFailOverAndCountRetries: GetLedgers and
// GetLedgerEntries go through the pool like the other methods, so a
// provider that answers 503 is passed over for the next one, and RetryCount
// sums the retries fired against every provider, the failed one included.
func TestPoolLedgerMethodsFailOverAndCountRetries(t *testing.T) {
	down := unavailableSrv(t)
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		switch req.Method {
		case "getNetwork":
			_, _ = w.Write(rpcResponse(req.ID, Network{Passphrase: testPassphrase, ProtocolVersion: 29}))
		case "getLedgers":
			_, _ = w.Write(rpcResponse(req.ID, LedgersPage{OldestLedger: 1, LatestLedger: 5, Ledgers: []Ledger{{Sequence: 5}}}))
		case "getLedgerEntries":
			_, _ = w.Write(rpcResponse(req.ID, LedgerEntries{LatestLedger: 5}))
		default:
			http.Error(w, "unknown method", 400)
		}
	}))
	t.Cleanup(good.Close)
	p, err := NewPool(PoolConfig{
		URLs:        []string{down.URL, good.URL},
		Passphrase:  testPassphrase,
		Timeout:     500 * time.Millisecond,
		MaxAttempts: 2, // one retry against the 503 provider before failing over
		BaseBackoff: time.Millisecond,
		MaxBackoff:  5 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	page, err := p.GetLedgers(ctx, LedgersRequest{StartLedger: 5, Limit: 1})
	if err != nil || page.LatestLedger != 5 || len(page.Ledgers) != 1 || page.Ledgers[0].Sequence != 5 {
		t.Fatalf("GetLedgers = %+v, %v", page, err)
	}
	entries, err := p.GetLedgerEntries(ctx, []string{"AAAA"})
	if err != nil || entries.LatestLedger != 5 {
		t.Fatalf("GetLedgerEntries = %+v, %v", entries, err)
	}
	if n := p.RetryCount(); n < 1 {
		t.Fatalf("RetryCount = %d, want the retry fired against the 503 provider", n)
	}
}
