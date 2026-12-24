package ingest

import (
	"context"
	"errors"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/rpc"
)

// rejectingRPC answers getLatestLedger like pageRPC and rejects every
// getLedgers call with err, as a load-balanced node behind the tip does.
type rejectingRPC struct {
	pageRPC
	err error
}

func (r *rejectingRPC) GetLedgers(context.Context, rpc.LedgersRequest) (rpc.LedgersPage, error) {
	return rpc.LedgersPage{}, r.err
}

func TestOutOfRangeGetLedgersIsMarked(t *testing.T) {
	behind := &rpc.Error{Code: -32600, Message: "start ledger (6398434) must be between the oldest ledger: 2 and the latest ledger: 6398433 for this rpc instance"}
	tests := []struct {
		name   string
		err    error
		marked bool
	}{
		{"invalid request from a node behind the tip is marked", behind, true},
		{"internal error is not marked", &rpc.Error{Code: -32603, Message: "internal"}, false},
		{"invalid params is not marked", &rpc.Error{Code: -32602, Message: "bad limit"}, false},
		{"transport error is not marked", &rpc.HTTPError{Status: 503}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			src := &LedgerSource{RPC: &rejectingRPC{pageRPC: pageRPC{oldest: 2, latest: 6398434}, err: tc.err}}
			_, werr := src.Window(context.Background())
			_, ferr := src.Fetch(context.Background(), 6398434)
			for name, err := range map[string]error{"Window": werr, "Fetch": ferr} {
				if err == nil {
					t.Fatalf("%s: no error", name)
				}
				if got := errors.Is(err, ErrLedgerOutOfRange); got != tc.marked {
					t.Fatalf("%s: errors.Is(ErrLedgerOutOfRange) = %v, want %v (%v)", name, got, tc.marked, err)
				}
				if !errors.Is(err, tc.err) {
					t.Fatalf("%s: the RPC's own error is no longer reachable: %v", name, err)
				}
			}
		})
	}
}
