package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stellar/go-stellar-sdk/xdr"

	"github.com/Soroban-CII/soroindex/internal/rpc"
)

// Code fetching and its failure modes (#303). An untested branch here is a
// Wasm recorded as archived when the node simply errored, or — worse — code
// accepted for the wrong hash, which is a contract indexed against somebody
// else's bytes.

func codeHash(n byte) string {
	var h [32]byte
	h[31] = n
	return hex.EncodeToString(h[:])
}

// errRPC fails every getLedgerEntries call, for the branch where the node is
// unreachable rather than missing an entry.
type errRPC struct {
	entryRPC
	err   error
	calls atomic.Int32
}

func (e *errRPC) GetLedgerEntries(context.Context, []string) (rpc.LedgerEntries, error) {
	e.calls.Add(1)
	return rpc.LedgerEntries{}, e.err
}

// wrongCodeRPC answers every key with code whose hash does not match the key
// that was asked for — a node lying, or a key/response mix-up.
type wrongCodeRPC struct {
	entryRPC
	latest uint32
}

func (w *wrongCodeRPC) GetLedgerEntries(_ context.Context, keys []string) (rpc.LedgerEntries, error) {
	res := rpc.LedgerEntries{LatestLedger: w.latest}
	var other xdr.Hash
	other[0] = 0xff
	for _, k := range keys {
		data := xdr.LedgerEntryData{
			Type:         xdr.LedgerEntryTypeContractCode,
			ContractCode: &xdr.ContractCodeEntry{Hash: other, Code: []byte{0x00, 0x61, 0x73, 0x6d}},
		}
		s, err := xdr.MarshalBase64(data)
		if err != nil {
			return res, err
		}
		live := w.latest + 10
		res.Entries = append(res.Entries, rpc.LedgerEntry{Key: k, XDR: s, LiveUntilLedgerSeq: &live})
	}
	return res, nil
}

// junkRPC answers with an entry whose XDR does not decode as contract code.
type junkRPC struct {
	entryRPC
	latest uint32
}

func (j *junkRPC) GetLedgerEntries(_ context.Context, keys []string) (rpc.LedgerEntries, error) {
	res := rpc.LedgerEntries{LatestLedger: j.latest}
	for _, k := range keys {
		live := j.latest + 10
		res.Entries = append(res.Entries, rpc.LedgerEntry{Key: k, XDR: "not base64 xdr!!", LiveUntilLedgerSeq: &live})
	}
	return res, nil
}

func newEntryRPC(t testing.TB, latest uint32, code map[string][]byte) *entryRPC {
	t.Helper()
	return &entryRPC{
		t: t, latest: latest, code: code,
		data: map[string]xdr.ContractDataEntry{}, lastMod: map[string]uint32{},
		expired: map[string]bool{},
	}
}

// FetchCode is the wrapper every caller uses; it must behave as
// FetchCodeWith at the default concurrency.
func TestFetchCodeReturnsLiveCodeAndMarksTheRestArchived(t *testing.T) {
	ctx := context.Background()
	present, absent := codeHash(1), codeHash(2)
	wasm := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0, 0, 0}
	r := newEntryRPC(t, 100, map[string][]byte{present: wasm})

	got, err := FetchCode(ctx, r, []string{present, absent}, XDRBudget{})
	if err != nil {
		t.Fatalf("FetchCode: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d results, want one per hash", len(got))
	}
	if string(got[present].Bytes) != string(wasm) || got[present].Archived {
		t.Errorf("present code = %+v, want the bytes and Archived false", got[present])
	}
	// A hash the node does not return is archived, not missing from the map:
	// the caller needs to record *why* there is no code.
	if got[absent].Bytes != nil || !got[absent].Archived {
		t.Errorf("absent code = %+v, want Archived true and no bytes", got[absent])
	}
}

// A TTL below the node's latest ledger is archival, even though the entry
// came back.
func TestFetchCodeTreatsAnExpiredTTLAsArchived(t *testing.T) {
	ctx := context.Background()
	hash := codeHash(1)
	r := newEntryRPC(t, 100, map[string][]byte{hash: {0x00, 0x61, 0x73, 0x6d}})
	key, err := ContractCodeKey(hash)
	if err != nil {
		t.Fatal(err)
	}
	r.expired[key] = true

	got, err := FetchCode(ctx, r, []string{hash}, XDRBudget{})
	if err != nil {
		t.Fatalf("FetchCode: %v", err)
	}
	if !got[hash].Archived || got[hash].Bytes != nil {
		t.Errorf("expired code = %+v, want Archived true and no bytes", got[hash])
	}
}

func TestFetchCodeWithRejectsBadInputBeforeCallingTheNode(t *testing.T) {
	ctx := context.Background()
	r := &errRPC{entryRPC: *newEntryRPC(t, 100, nil), err: errors.New("should not be called")}

	if _, err := FetchCodeWith(ctx, r, []string{"not-a-hash"}, 2, XDRBudget{}); err == nil {
		t.Fatal("FetchCodeWith with a bad hash = nil error, want one")
	}
	if n := r.calls.Load(); n != 0 {
		t.Errorf("the node was called %d times for an input that never validated", n)
	}
}

func TestFetchCodeWithSurfacesNodeAndDecodeFailures(t *testing.T) {
	ctx := context.Background()
	hash := codeHash(1)

	t.Run("the node errors", func(t *testing.T) {
		want := errors.New("rpc is down")
		r := &errRPC{entryRPC: *newEntryRPC(t, 100, nil), err: want}
		got, err := FetchCodeWith(ctx, r, []string{hash}, 2, XDRBudget{})
		if err == nil {
			t.Fatalf("FetchCodeWith = %v, want the node's error", got)
		}
		if !errors.Is(err, want) {
			t.Errorf("error = %v, want it to wrap the node's", err)
		}
		if !strings.Contains(err.Error(), "fetch code batch at 0") {
			t.Errorf("error = %q, want it to name the batch offset", err)
		}
		// Nothing is returned on error: a partial map would be read as "the
		// rest is archived".
		if got != nil {
			t.Errorf("result = %v on error, want nil", got)
		}
	})

	t.Run("the entry does not decode", func(t *testing.T) {
		r := &junkRPC{entryRPC: *newEntryRPC(t, 100, nil), latest: 100}
		_, err := FetchCodeWith(ctx, r, []string{hash}, 2, XDRBudget{})
		if err == nil {
			t.Fatal("undecodable entry = nil error, want one")
		}
		if !strings.Contains(err.Error(), "undecodable") {
			t.Errorf("error = %q, want it to say the entry was undecodable", err)
		}
	})

	// The identity check: code whose own hash is not the key asked for must
	// never be stored against that key.
	t.Run("the node returns code for the wrong hash", func(t *testing.T) {
		r := &wrongCodeRPC{entryRPC: *newEntryRPC(t, 100, nil), latest: 100}
		_, err := FetchCodeWith(ctx, r, []string{hash}, 2, XDRBudget{})
		if err == nil {
			t.Fatal("mismatched code = nil error, want one")
		}
		if !strings.Contains(err.Error(), "node returned code") {
			t.Errorf("error = %q, want it to report the mismatch", err)
		}
	})
}

// More hashes than one getLedgerEntries call takes are split into batches, and
// every batch's results land in the same map.
func TestFetchCodeWithBatchesLargeInputs(t *testing.T) {
	ctx := context.Background()
	total := rpc.MaxLedgerEntryKeys + 5
	hashes := make([]string, 0, total)
	code := map[string][]byte{}
	for i := range total {
		var h [32]byte
		h[0], h[1] = byte(i/256), byte(i%256)
		hex := hex.EncodeToString(h[:])
		hashes = append(hashes, hex)
		code[hex] = []byte{0x00, 0x61, 0x73, 0x6d, byte(i)}
	}
	r := newEntryRPC(t, 100, code)

	got, err := FetchCodeWith(ctx, r, hashes, 4, XDRBudget{})
	if err != nil {
		t.Fatalf("FetchCodeWith: %v", err)
	}
	if len(got) != total {
		t.Fatalf("got %d results, want %d", len(got), total)
	}
	if r.calls < 2 {
		t.Errorf("the node was called %d times, want the input split into batches", r.calls)
	}
	for _, h := range hashes {
		if got[h].Archived || len(got[h].Bytes) == 0 {
			t.Fatalf("hash %s came back archived or empty: %+v", h[:8], got[h])
		}
	}
}

// ledgerKeyHash is how a TTL entry is matched to the entry it extends, so it
// has to agree with the SHA-256 of the key's own XDR.
func TestLedgerKeyHashMatchesTheKeyEncoding(t *testing.T) {
	var h xdr.Hash
	h[0] = 7
	key := xdr.LedgerKey{Type: xdr.LedgerEntryTypeContractCode, ContractCode: &xdr.LedgerKeyContractCode{Hash: h}}

	got, err := ledgerKeyHash(key)
	if err != nil {
		t.Fatalf("ledgerKeyHash: %v", err)
	}
	raw, err := key.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	if got != sha256.Sum256(raw) {
		t.Errorf("ledgerKeyHash = %x, want the sha256 of the key XDR", got)
	}

	// Two different keys cannot share a hash, which is what makes the match
	// unambiguous.
	var other xdr.Hash
	other[0] = 8
	second, err := ledgerKeyHash(xdr.LedgerKey{Type: xdr.LedgerEntryTypeContractCode, ContractCode: &xdr.LedgerKeyContractCode{Hash: other}})
	if err != nil {
		t.Fatal(err)
	}
	if got == second {
		t.Error("two different ledger keys hashed the same")
	}
}

// forEach is the bounded worker pool every fetch runs on. Its contract is
// that the first error cancels the rest and that no goroutine outlives the
// call — both are what keep a failed sync from leaking work.
func TestForEach(t *testing.T) {
	t.Run("runs every index exactly once", func(t *testing.T) {
		var mu sync.Mutex
		seen := map[int]int{}
		if err := forEach(context.Background(), 50, 4, func(_ context.Context, i int) error {
			mu.Lock()
			defer mu.Unlock()
			seen[i]++
			return nil
		}); err != nil {
			t.Fatalf("forEach: %v", err)
		}
		if len(seen) != 50 {
			t.Fatalf("ran %d of 50 indexes", len(seen))
		}
		for i, n := range seen {
			if n != 1 {
				t.Errorf("index %d ran %d times, want once", i, n)
			}
		}
	})

	t.Run("the first error is returned and cancels the rest", func(t *testing.T) {
		want := errors.New("boom")
		var cancelled atomic.Int32
		// Index 0 waits until another call is in flight before failing, so
		// "the failure cancels work already running" is actually what gets
		// tested rather than whichever goroutine happened to be scheduled.
		inFlight := make(chan struct{}, 1)
		err := forEach(context.Background(), 200, 4, func(ctx context.Context, i int) error {
			if i == 0 {
				<-inFlight
				return want
			}
			select {
			case inFlight <- struct{}{}:
			default:
			}
			<-ctx.Done() // the failure must cancel us rather than hang
			cancelled.Add(1)
			return ctx.Err()
		})
		if !errors.Is(err, want) {
			t.Fatalf("error = %v, want the first one returned", err)
		}
		if cancelled.Load() == 0 {
			t.Error("no in-flight call observed the cancellation")
		}
	})

	t.Run("zero work reports the context's state", func(t *testing.T) {
		if err := forEach(context.Background(), 0, 4, func(context.Context, int) error {
			t.Fatal("fn ran for n = 0")
			return nil
		}); err != nil {
			t.Errorf("forEach(n=0) = %v, want nil", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := forEach(ctx, 0, 4, nil); !errors.Is(err, context.Canceled) {
			t.Errorf("forEach(n=0, cancelled) = %v, want context.Canceled", err)
		}
	})

	t.Run("a non-positive worker count falls back to the default", func(t *testing.T) {
		var peak, live atomic.Int32
		err := forEach(context.Background(), 64, 0, func(context.Context, int) error {
			n := live.Add(1)
			for {
				p := peak.Load()
				if n <= p || peak.CompareAndSwap(p, n) {
					break
				}
			}
			live.Add(-1)
			return nil
		})
		if err != nil {
			t.Fatalf("forEach: %v", err)
		}
		if peak.Load() > int32(DefaultConcurrency) {
			t.Errorf("peak concurrency %d exceeded the default %d", peak.Load(), DefaultConcurrency)
		}
	})
}

var _ = fmt.Sprint
