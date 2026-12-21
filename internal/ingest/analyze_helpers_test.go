package ingest

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/stellar/go-stellar-sdk/xdr"

	"github.com/Soroban-CII/soroindex/internal/match"
	"github.com/Soroban-CII/soroindex/internal/rpc"
	"github.com/Soroban-CII/soroindex/rules"
)

// Small readers around analysis results and ledger entries (#303). Each is
// consulted while applying a ledger, so an untested one is a wrong fact
// recorded rather than a visible failure.

func testRuleFiles(t *testing.T) []match.RuleFile {
	t.Helper()
	rf, err := match.LoadRules(rules.FS)
	if err != nil {
		t.Fatal(err)
	}
	if len(rf) == 0 {
		t.Fatal("no rule files loaded")
	}
	return rf
}

// Archived is the result recorded for code the node would not give us. It has
// to produce a complete result — a no_spec match per rule file — rather than
// an empty one, or a later recompute would read "no rules were loaded" where
// the truth is "the code was gone".
func TestArchivedResultIsCompleteForEveryRuleFile(t *testing.T) {
	rf := testRuleFiles(t)
	got := Archived(codeHash(9), rf)

	if got.Hash != codeHash(9) {
		t.Errorf("hash = %q, want the hash asked for", got.Hash)
	}
	if got.ParseStatus != ParseArchived {
		t.Errorf("parse_status = %q, want %q", got.ParseStatus, ParseArchived)
	}
	if len(got.Matches) != len(rf) {
		t.Fatalf("matches = %d, want one per rule file (%d)", len(got.Matches), len(rf))
	}
	for _, m := range got.Matches {
		if m.Status != "no_spec" {
			t.Errorf("SEP-%d status = %q, want no_spec: there was no code to inspect", m.SEP, m.Status)
		}
	}
	// Archived code declares nothing, because there was no meta to read.
	if len(got.Claims.SEPs) != 0 {
		t.Errorf("claims = %v, want none", got.Claims.SEPs)
	}
	if got.ParseError != "" {
		t.Errorf("parse_error = %q, want empty: archival is not a parse failure", got.ParseError)
	}

	// With no rule files there is nothing to say no_spec about, and the
	// result is still well formed rather than nil.
	bare := Archived(codeHash(9), nil)
	if bare.ParseStatus != ParseArchived || len(bare.Matches) != 0 {
		t.Errorf("Archived with no rules = %+v", bare)
	}
}

func TestWasmResultMatchForAndDeclares(t *testing.T) {
	rf := testRuleFiles(t)
	w := Archived(codeHash(1), rf)
	w.Claims.SEPs = []int{41, 48}

	t.Run("MatchFor finds a covered SEP", func(t *testing.T) {
		m, ok := w.MatchFor(rf[0].SEP)
		if !ok {
			t.Fatalf("MatchFor(%d) reported no rule file, want the loaded one", rf[0].SEP)
		}
		if m.SEP != rf[0].SEP {
			t.Errorf("match = SEP-%d, want SEP-%d", m.SEP, rf[0].SEP)
		}
	})

	t.Run("MatchFor reports false rather than a zero match", func(t *testing.T) {
		m, ok := w.MatchFor(999999)
		if ok {
			t.Fatalf("MatchFor(999999) = %+v, true; want false", m)
		}
		// The distinction matters: a zero Result with ok true would read as
		// "SEP-999999 did not match" instead of "nothing rules on it".
		if m.SEP != 0 || m.Status != "" {
			t.Errorf("match = %+v, want the zero value when not found", m)
		}
	})

	t.Run("Declares reads the parsed meta", func(t *testing.T) {
		for _, tt := range []struct {
			sep  int
			want bool
		}{{41, true}, {48, true}, {40, false}, {0, false}} {
			if got := w.Declares(tt.sep); got != tt.want {
				t.Errorf("Declares(%d) = %t, want %t", tt.sep, got, tt.want)
			}
		}
		// Declares is about the meta, not the rules: a SEP can be declared
		// with no rule file, and ruled on without being declared.
		empty := WasmResult{}
		if empty.Declares(41) {
			t.Error("a result with no claims declared SEP-41")
		}
	})
}

func TestDecodeContractDataBase64(t *testing.T) {
	var contract xdr.Hash
	contract[0] = 1
	// Every ScVal arm has to be populated: marshalling a union whose arm is
	// nil panics rather than erroring.
	tag := xdr.ScString("v1")
	val := xdr.ScBytes{0xde, 0xad}
	entry := xdr.ContractDataEntry{
		Contract:   xdr.ScAddress{Type: xdr.ScAddressTypeScAddressTypeContract, ContractId: (*xdr.ContractId)(&contract)},
		Key:        xdr.ScVal{Type: xdr.ScValTypeScvExecutableTag, ExecutableTag: &tag},
		Val:        xdr.ScVal{Type: xdr.ScValTypeScvBytes, Bytes: &val},
		Durability: xdr.ContractDataDurabilityPersistent,
	}
	encoded, err := xdr.MarshalBase64(entry)
	if err != nil {
		t.Fatal(err)
	}

	got, err := DecodeContractDataBase64(encoded, XDRBudget{}.Code())
	if err != nil {
		t.Fatalf("DecodeContractDataBase64: %v", err)
	}
	if got.Durability != xdr.ContractDataDurabilityPersistent {
		t.Errorf("durability = %v, want persistent", got.Durability)
	}

	for _, tt := range []struct {
		name  string
		input string
	}{
		{"not base64", "not base64!!"},
		{"base64 of nothing useful", base64.StdEncoding.EncodeToString([]byte{0xff, 0xff, 0xff, 0xff})},
		{"empty", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := DecodeContractDataBase64(tt.input, XDRBudget{}.Code())
			if err == nil {
				t.Fatalf("DecodeContractDataBase64(%.16q) = %+v, want an error", tt.input, got)
			}
			if !strings.Contains(err.Error(), "decode contract data") {
				t.Errorf("error = %q, want it to name the decode", err)
			}
		})
	}
}

func TestRefString(t *testing.T) {
	for _, tt := range []struct {
		name       string
		owner, tag string
		want       string
	}{
		// Both empty means "no reference", which must render as empty rather
		// than as a bare colon that would read like a real reference.
		{"no reference", "", "", ""},
		{"owner and tag", "CONTRACT", "v1", "CONTRACT:v1"},
		{"tag only", "", "v1", ":v1"},
		{"owner only", "CONTRACT", "", "CONTRACT:"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := refString(tt.owner, tt.tag); got != tt.want {
				t.Errorf("refString(%q, %q) = %q, want %q", tt.owner, tt.tag, got, tt.want)
			}
		})
	}
}

// hashRPC serves getLedgers for LedgerHash: one ledger, optionally with the
// hash field left empty the way some nodes do.
type hashRPC struct {
	entryRPC
	seq      uint32
	hash     string
	absent   bool
	err      error
	metadata string
}

func (h *hashRPC) GetLedgers(context.Context, rpc.LedgersRequest) (rpc.LedgersPage, error) {
	if h.err != nil {
		return rpc.LedgersPage{}, h.err
	}
	if h.absent {
		return rpc.LedgersPage{}, nil
	}
	return rpc.LedgersPage{Ledgers: []rpc.Ledger{{
		Sequence: h.seq, Hash: h.hash, MetadataXDR: h.metadata,
	}}}, nil
}

// LedgerHash backs the reset checkpoint, so "the node did not return this
// ledger" must be a distinguishable error rather than an empty hash.
func TestLedgerHash(t *testing.T) {
	ctx := context.Background()
	src := func(r RPC) *LedgerSource { return &LedgerSource{RPC: r} }

	t.Run("uses the hash field when the node sets it", func(t *testing.T) {
		r := &hashRPC{entryRPC: *newEntryRPC(t, 100, nil), seq: 50, hash: codeHash(3)}
		got, err := src(r).LedgerHash(ctx, 50)
		if err != nil {
			t.Fatalf("LedgerHash: %v", err)
		}
		if got != codeHash(3) {
			t.Errorf("hash = %q, want the node's", got)
		}
	})

	t.Run("a missing ledger is a gap, not an empty hash", func(t *testing.T) {
		r := &hashRPC{entryRPC: *newEntryRPC(t, 100, nil), absent: true}
		got, err := src(r).LedgerHash(ctx, 50)
		if !errors.Is(err, ErrLedgerGap) {
			t.Fatalf("error = %v, want ErrLedgerGap", err)
		}
		if got != "" {
			t.Errorf("hash = %q on error, want empty", got)
		}
	})

	t.Run("the wrong ledger is also a gap", func(t *testing.T) {
		r := &hashRPC{entryRPC: *newEntryRPC(t, 100, nil), seq: 51, hash: codeHash(3)}
		if _, err := src(r).LedgerHash(ctx, 50); !errors.Is(err, ErrLedgerGap) {
			t.Errorf("error = %v, want ErrLedgerGap when the node answers a different ledger", err)
		}
	})

	t.Run("an RPC failure is wrapped with the ledger", func(t *testing.T) {
		want := errors.New("node down")
		r := &hashRPC{entryRPC: *newEntryRPC(t, 100, nil), err: want}
		_, err := src(r).LedgerHash(ctx, 50)
		if !errors.Is(err, want) {
			t.Fatalf("error = %v, want it to wrap the node's", err)
		}
		if !strings.Contains(err.Error(), "getLedgers 50") {
			t.Errorf("error = %q, want it to name the ledger", err)
		}
	})

	t.Run("an empty hash falls back to the metadata and reports a bad one", func(t *testing.T) {
		r := &hashRPC{entryRPC: *newEntryRPC(t, 100, nil), seq: 50, metadata: "not base64 xdr!!"}
		if _, err := src(r).LedgerHash(ctx, 50); err == nil {
			t.Error("undecodable metadata with no hash field = nil error, want one")
		}
	})
}
