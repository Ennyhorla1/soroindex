package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/stellar/go-stellar-sdk/strkey"

	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
)

// Query-parameter parsing and the lookup/stream reads (#301). These are the
// store's own input validation: the API hands them untrusted strings, and
// everything downstream assumes they were checked here. They were covered
// only through internal/api's HTTP tests, so this package measured them as
// untested.

func strkeyContract(t *testing.T, n byte) string {
	t.Helper()
	var raw [32]byte
	raw[31] = n
	id, err := strkey.Encode(strkey.VersionByteContract, raw[:])
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestParseSEPs(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  []int
		bad   bool
	}{
		{name: "empty is an empty list, not an error", input: "", want: []int{}},
		{name: "one", input: "41", want: []int{41}},
		{name: "several keep their order", input: "41,40,48", want: []int{41, 40, 48}},
		{name: "duplicates collapse to the first position", input: "41,40,41", want: []int{41, 40}},
		{name: "not a number", input: "forty-one", bad: true},
		{name: "zero", input: "0", bad: true},
		{name: "negative", input: "-41", bad: true},
		{name: "above the ceiling", input: "1000000", bad: true},
		// "041" parses as 41 but is not its canonical form; accepting it would
		// make two spellings of one filter.
		{name: "leading zero", input: "041", bad: true},
		{name: "surrounding space", input: " 41", bad: true},
		{name: "empty element", input: "41,,40", bad: true},
		{name: "trailing comma", input: "41,", bad: true},
		{name: "over the length cap", input: strings.Repeat("41,", 2000), bad: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseSEPs(tt.input)
			if tt.bad {
				if err == nil {
					t.Fatalf("ParseSEPs(%.32q) = %v, want an error", tt.input, got)
				}
				if !errors.Is(err, ErrBadQuery) {
					t.Errorf("error = %v, want it to wrap ErrBadQuery", err)
				}
				if got != nil {
					t.Errorf("list = %v on error, want nil", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseSEPs(%q): %v", tt.input, err)
			}
			if fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Errorf("ParseSEPs(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

// More than 100 distinct SEPs is rejected even though each one is valid: the
// cap bounds the query, not the syntax.
func TestParseSEPsCapsTheNumberOfDistinctSEPs(t *testing.T) {
	parts := make([]string, 101)
	for i := range parts {
		parts[i] = fmt.Sprint(i + 1)
	}
	if _, err := ParseSEPs(strings.Join(parts, ",")); !errors.Is(err, ErrBadQuery) {
		t.Errorf("101 distinct SEPs = %v, want ErrBadQuery", err)
	}
	// Exactly 100 is allowed, so the boundary is the documented one.
	if got, err := ParseSEPs(strings.Join(parts[:100], ",")); err != nil || len(got) != 100 {
		t.Errorf("100 distinct SEPs = (%d, %v), want 100 and no error", len(got), err)
	}
}

func TestParseContractIDs(t *testing.T) {
	first, second := strkeyContract(t, 1), strkeyContract(t, 2)

	t.Run("duplicates collapse and order is kept", func(t *testing.T) {
		got, err := ParseContractIDs(strings.Join([]string{second, first, second}, ","))
		if err != nil {
			t.Fatalf("ParseContractIDs: %v", err)
		}
		if len(got) != 2 || got[0] != second || got[1] != first {
			t.Errorf("ids = %v, want [second first]", got)
		}
	})

	t.Run("empty is rejected with a reason", func(t *testing.T) {
		_, err := ParseContractIDs("")
		if !errors.Is(err, ErrBadQuery) {
			t.Fatalf("error = %v, want ErrBadQuery", err)
		}
		if !strings.Contains(err.Error(), "ids is empty") {
			t.Errorf("error = %q, want it to say the list was empty", err)
		}
	})

	t.Run("the error names the 1-based position of the first bad entry", func(t *testing.T) {
		_, err := ParseContractIDs(strings.Join([]string{first, second, "not-an-id"}, ","))
		if !errors.Is(err, ErrBadQuery) {
			t.Fatalf("error = %v, want ErrBadQuery", err)
		}
		if !strings.Contains(err.Error(), "entry 3") {
			t.Errorf("error = %q, want it to name entry 3", err)
		}
	})

	t.Run("over the cap", func(t *testing.T) {
		many := make([]string, MaxLookupIDs+1)
		for i := range many {
			many[i] = first
		}
		_, err := ParseContractIDs(strings.Join(many, ","))
		if !errors.Is(err, ErrBadQuery) {
			t.Fatalf("error = %v, want ErrBadQuery", err)
		}
		if !strings.Contains(err.Error(), fmt.Sprint(MaxLookupIDs)) {
			t.Errorf("error = %q, want it to name the cap", err)
		}
	})
}

func TestValidateContractIDRejectsNonContractStrkeys(t *testing.T) {
	var raw [32]byte
	account, err := strkey.Encode(strkey.VersionByteAccountID, raw[:])
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		id   string
	}{
		{"empty", ""},
		{"not a strkey", "hello"},
		{"an account strkey", account},
		{"truncated", strkeyContract(t, 1)[:20]},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := ValidateContractID(tt.id); !errors.Is(err, ErrBadQuery) {
				t.Errorf("ValidateContractID(%q) = %v, want ErrBadQuery", tt.id, err)
			}
		})
	}
	if err := ValidateContractID(strkeyContract(t, 1)); err != nil {
		t.Errorf("a valid contract ID was rejected: %v", err)
	}
}

// lookupFixture seeds two contracts — one wasm with claims, one SAC — and
// returns a read-only store over them.
func lookupFixture(t *testing.T) *Store {
	t.Helper()
	s, path := openTest(t)
	ctx := context.Background()
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hash := fmt.Sprintf("%064x", 1)
	if err := tx.UpsertWasm(ctx, WasmRow{
		Hash: hash, HasMeta: true, HasSpec: true, MetaJSON: "[]",
		ParseStatus: "ok", ParserVersion: "1",
		FunctionsJSON: `[{"name":"transfer","inputs":["address","address","i128"],"output":"void"}]`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.ReplaceClaims(ctx, hash, "sep47-meta", []ClaimRow{{SEP: 41, RawToken: "41"}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.UpsertContract(ctx, ContractRow{
		ID: strkeyContract(t, 1), Kind: "wasm", CurrentWasmHash: hash,
		CreatedLedger: 10, UpdatedLedger: 100,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.SetVersion(ctx, Version{ContractID: strkeyContract(t, 1), WasmHash: hash, FromLedger: 100}); err != nil {
		t.Fatal(err)
	}
	if err := tx.UpsertContract(ctx, ContractRow{
		ID: strkeyContract(t, 2), Kind: "sac", SACAsset: "USDC:GA",
		CreatedLedger: 20, UpdatedLedger: 100,
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.SetLastLedger(ctx, 100); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	ro, err := Open(ctx, path, Options{Passphrase: testnet, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ro.Close() })
	return ro
}

func TestLookupContracts(t *testing.T) {
	s := lookupFixture(t)
	ctx := context.Background()
	known, sac, unknown := strkeyContract(t, 1), strkeyContract(t, 2), strkeyContract(t, 99)

	t.Run("found and not-found are reported separately, in request order", func(t *testing.T) {
		got, err := s.LookupContracts(ctx, []string{sac, unknown, known})
		if err != nil {
			t.Fatalf("LookupContracts: %v", err)
		}
		if len(got.Contracts) != 2 || got.Contracts[0].ID != sac || got.Contracts[1].ID != known {
			t.Errorf("contracts = %+v, want the SAC then the wasm", got.Contracts)
		}
		if len(got.NotFound) != 1 || got.NotFound[0] != unknown {
			t.Errorf("not_found = %v, want the unknown id", got.NotFound)
		}
		if got.AsOfLedger != 100 || got.ParserVersion != sepmeta.ParserVersion {
			t.Errorf("provenance = (%d, %q), want (100, %q)", got.AsOfLedger, got.ParserVersion, sepmeta.ParserVersion)
		}
	})

	t.Run("an all-unknown lookup is empty rather than an error", func(t *testing.T) {
		got, err := s.LookupContracts(ctx, []string{unknown})
		if err != nil {
			t.Fatalf("LookupContracts: %v", err)
		}
		if len(got.Contracts) != 0 || len(got.NotFound) != 1 {
			t.Errorf("got = %+v, want nothing found and one missing", got)
		}
	})

	// The IDs are validated again here even though callers pass them from
	// ParseContractIDs, so the store never queries with an unchecked value.
	t.Run("input is revalidated", func(t *testing.T) {
		for _, ids := range [][]string{nil, {}, {"not-an-id"}} {
			if _, err := s.LookupContracts(ctx, ids); !errors.Is(err, ErrBadQuery) {
				t.Errorf("LookupContracts(%v) = %v, want ErrBadQuery", ids, err)
			}
		}
		many := make([]string, MaxLookupIDs+1)
		for i := range many {
			many[i] = known
		}
		if _, err := s.LookupContracts(ctx, many); !errors.Is(err, ErrBadQuery) {
			t.Errorf("over the cap = %v, want ErrBadQuery", err)
		}
	})
}

func TestVersionChanges(t *testing.T) {
	s := lookupFixture(t)
	ctx := context.Background()

	t.Run("returns changes after a ledger", func(t *testing.T) {
		got, err := s.VersionChanges(ctx, 0, 0)
		if err != nil {
			t.Fatalf("VersionChanges: %v", err)
		}
		if len(got) != 1 || got[0].ContractID != strkeyContract(t, 1) || got[0].Ledger != 100 {
			t.Fatalf("changes = %+v, want the one upgrade at ledger 100", got)
		}
		if got[0].Kind != "wasm" {
			t.Errorf("kind = %q, want wasm", got[0].Kind)
		}
	})

	t.Run("after excludes everything at or before it", func(t *testing.T) {
		got, err := s.VersionChanges(ctx, 100, 0)
		if err != nil {
			t.Fatalf("VersionChanges: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("changes after ledger 100 = %+v, want none", got)
		}
	})

	t.Run("the limit is bounded", func(t *testing.T) {
		for _, limit := range []int{-1, 10001} {
			if _, err := s.VersionChanges(ctx, 0, limit); !errors.Is(err, ErrBadQuery) {
				t.Errorf("VersionChanges(limit=%d) = %v, want ErrBadQuery", limit, err)
			}
		}
		// The boundaries themselves are accepted.
		for _, limit := range []int{1, 10000} {
			if _, err := s.VersionChanges(ctx, 0, limit); err != nil {
				t.Errorf("VersionChanges(limit=%d) = %v, want no error", limit, err)
			}
		}
	})
}

func TestFunctionsAndAnnotateContract(t *testing.T) {
	s := lookupFixture(t)
	ctx := context.Background()
	hash := fmt.Sprintf("%064x", 1)

	fns, ok, err := s.Functions(ctx, hash)
	if err != nil || !ok {
		t.Fatalf("Functions = (%v, %t, %v), want the stored signatures", fns, ok, err)
	}
	if len(fns) != 1 || fns[0].Name != "transfer" {
		t.Errorf("functions = %+v, want one transfer signature", fns)
	}

	// An unknown hash reports no signatures rather than an error: nothing was
	// analyzed, which is different from an analysis that failed.
	if fns, ok, err := s.Functions(ctx, fmt.Sprintf("%064x", 99)); err != nil || ok || fns != nil {
		t.Errorf("Functions for an unknown hash = (%v, %t, %v), want (nil, false, nil)", fns, ok, err)
	}

	t.Run("AnnotateContract fills matched_version on inferred claims", func(t *testing.T) {
		d := &ContractDetail{
			WasmHash: &hash,
			Claims: []ClaimDetail{
				{SEP: 41, Inferred: &InferredDetail{Status: "match"}},
				{SEP: 48, Inferred: &InferredDetail{Status: "no_spec"}},
				{SEP: 40},
			},
		}
		resolve := func(sep int, fns []sepmeta.FnSig) string {
			if sep == 41 && len(fns) == 1 {
				return "v1.2.3"
			}
			return ""
		}
		if err := s.AnnotateContract(ctx, d, resolve); err != nil {
			t.Fatalf("AnnotateContract: %v", err)
		}
		if d.Claims[0].Inferred.MatchedVersion == nil || *d.Claims[0].Inferred.MatchedVersion != "v1.2.3" {
			t.Errorf("SEP-41 matched_version = %v, want v1.2.3", d.Claims[0].Inferred.MatchedVersion)
		}
		// no_spec is left alone: there were no signatures to match against.
		if d.Claims[1].Inferred.MatchedVersion != nil {
			t.Errorf("no_spec claim was annotated: %v", *d.Claims[1].Inferred.MatchedVersion)
		}
		// A claim with no inferred half is untouched rather than panicked on.
		if d.Claims[2].Inferred != nil {
			t.Errorf("a claim without an inferred half gained one")
		}
	})

	t.Run("AnnotateContract is a no-op without a resolver or a wasm hash", func(t *testing.T) {
		d := &ContractDetail{WasmHash: &hash, Claims: []ClaimDetail{{SEP: 41, Inferred: &InferredDetail{Status: "match"}}}}
		if err := s.AnnotateContract(ctx, d, nil); err != nil {
			t.Fatalf("AnnotateContract(nil resolver): %v", err)
		}
		if d.Claims[0].Inferred.MatchedVersion != nil {
			t.Error("a nil resolver annotated anyway")
		}
		noHash := &ContractDetail{Claims: d.Claims}
		if err := s.AnnotateContract(ctx, noHash, func(int, []sepmeta.FnSig) string { return "v1" }); err != nil {
			t.Fatalf("AnnotateContract(no hash): %v", err)
		}
	})
}

// A client resuming the upgrade stream with after = N still learns what each
// upgrade replaced, even when the replaced version started at or before N
// and so is not part of the result.
func TestVersionChangesPreviousHashBeforeTheWindow(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	id := strkeyContract(t, 1)
	a, b, c := fmt.Sprintf("%064x", 0xa), fmt.Sprintf("%064x", 0xb), fmt.Sprintf("%064x", 0xc)
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.UpsertContract(ctx, ContractRow{ID: id, Kind: "wasm", CurrentWasmHash: c, CreatedLedger: 10, UpdatedLedger: 30}); err != nil {
		t.Fatal(err)
	}
	for _, v := range []Version{{ContractID: id, WasmHash: a, FromLedger: 10}, {ContractID: id, WasmHash: b, FromLedger: 20}, {ContractID: id, WasmHash: c, FromLedger: 30}} {
		if _, err := tx.SetVersion(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	str := func(p *string) string {
		if p == nil {
			return "null"
		}
		return *p
	}
	for _, tc := range []struct {
		after uint32
		want  []string // "ledger previous new" per change
	}{
		{0, []string{"10 null " + a, "20 " + a + " " + b, "30 " + b + " " + c}},
		{10, []string{"20 " + a + " " + b, "30 " + b + " " + c}},
		{20, []string{"30 " + b + " " + c}},
		{30, nil},
	} {
		got, err := s.VersionChanges(ctx, tc.after, 0)
		if err != nil {
			t.Fatalf("VersionChanges(%d): %v", tc.after, err)
		}
		var lines []string
		for _, ch := range got {
			lines = append(lines, fmt.Sprintf("%d %s %s", ch.Ledger, str(ch.PreviousHash), str(ch.NewHash)))
		}
		if !reflect.DeepEqual(lines, tc.want) {
			t.Errorf("VersionChanges(after=%d) =\n%q\nwant\n%q", tc.after, lines, tc.want)
		}
	}
}
