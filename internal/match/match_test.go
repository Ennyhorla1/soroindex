package match

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
)

func sep41(t *testing.T) RuleFile {
	t.Helper()
	return loadRule(t, 41)
}

func loadRule(t *testing.T, sep int) RuleFile {
	t.Helper()
	rules, err := LoadRules(os.DirFS("../../rules"))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rules {
		if r.SEP == sep {
			return r
		}
	}
	t.Fatalf("no rule file for SEP-%d", sep)
	return RuleFile{}
}

func TestMatchStructuralUDT(t *testing.T) {
	ruleJSON := `{
		"sep": 40,
		"ruleset_version": "sep40-v0.1.0",
		"source": "stellar/stellar-protocol sep-0040.md test version with long source description",
		"types": {
			"PriceData": {
				"kind": "struct",
				"fields": [["i128"], ["u64"]]
			},
			"Asset": {
				"kind": "union",
				"cases": [["Address"], ["Symbol"]]
			}
		},
		"required": [
			{"fn": "price", "inputs": [["udt:Asset"], ["u64"]], "output": ["Option<udt:PriceData>"]},
			{"fn": "base", "inputs": [], "output": ["udt:Asset"]}
		],
		"optional": []
	}`
	r, err := ParseRuleFile([]byte(ruleJSON))
	if err != nil {
		t.Fatalf("ParseRuleFile: %v", err)
	}

	t.Run("same-structure different-name matches", func(t *testing.T) {
		fns := []sepmeta.FnSig{
			fn("price", []string{"udt:CustomAsset", "u64"}, "Option<udt:CustomPriceData>"),
			fn("base", nil, "udt:CustomAsset"),
		}
		typeTable := sepmeta.TypeTable{
			"CustomPriceData": sepmeta.UDTDef{
				Name: "CustomPriceData",
				Kind: sepmeta.UDTKindStruct,
				Fields: []sepmeta.StructField{
					{Name: "amount", Type: "i128"},
					{Name: "time", Type: "u64"},
				},
			},
			"CustomAsset": sepmeta.UDTDef{
				Name: "CustomAsset",
				Kind: sepmeta.UDTKindUnion,
				Cases: []sepmeta.UnionCase{
					{Name: "StellarType", Types: []string{"Address"}},
					{Name: "OtherType", Types: []string{"Symbol"}},
				},
			},
		}
		res := WithTypes(fns, typeTable, r)
		if res.Status != StatusMatch || res.OKCount != 2 || len(res.Missing) != 0 || len(res.Mismatched) != 0 {
			t.Fatalf("expected match, got %+v", res)
		}
	})

	t.Run("same-name different-structure mismatches and reports structure", func(t *testing.T) {
		fns := []sepmeta.FnSig{
			fn("price", []string{"udt:Asset", "u64"}, "Option<udt:PriceData>"),
			fn("base", nil, "udt:Asset"),
		}
		typeTable := sepmeta.TypeTable{
			"PriceData": sepmeta.UDTDef{
				Name: "PriceData",
				Kind: sepmeta.UDTKindStruct,
				Fields: []sepmeta.StructField{
					{Name: "price", Type: "u128"},
					{Name: "timestamp", Type: "u64"},
				},
			},
			"Asset": sepmeta.UDTDef{
				Name: "Asset",
				Kind: sepmeta.UDTKindUnion,
				Cases: []sepmeta.UnionCase{
					{Name: "Stellar", Types: []string{"Address"}},
					{Name: "Other", Types: []string{"Symbol"}},
				},
			},
		}
		res := WithTypes(fns, typeTable, r)
		if res.Status != StatusPartial || res.OKCount != 1 || len(res.Mismatched) != 1 {
			t.Fatalf("expected partial match with 1 mismatch, got %+v", res)
		}
		mm := res.Mismatched[0]
		if mm.Fn != "price" || mm.Reason != "types" {
			t.Errorf("mismatch fn=%s reason=%s, want price types", mm.Fn, mm.Reason)
		}
		if len(mm.Expected.Outputs) != 1 || mm.Expected.Outputs[0] != "Option<struct(i128,u64)>" {
			t.Errorf("Expected.Outputs = %v, want Option<struct(i128,u64)>", mm.Expected.Outputs)
		}
		if len(mm.Actual.Outputs) != 1 || mm.Actual.Outputs[0] != "Option<struct(u128,u64)>" {
			t.Errorf("Actual.Outputs = %v, want Option<struct(u128,u64)>", mm.Actual.Outputs)
		}
	})

	t.Run("matches oracle_sep40 with rule declaring PriceData and Asset", func(t *testing.T) {
		wasmBytes, err := os.ReadFile("../../testdata/wasm/oracle_sep40.wasm")
		if err != nil {
			t.Fatal(err)
		}
		secs, err := sepmeta.ReadCustomSections(wasmBytes, []string{sepmeta.SectionSpec}, sepmeta.DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		spec, err := sepmeta.DecodeSpec(secs[sepmeta.SectionSpec], sepmeta.DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		fns := sepmeta.Functions(spec)
		tt := sepmeta.UDTTable(spec)

		res := WithTypes(fns, tt, r)
		if res.Status != StatusMatch || res.OKCount != 2 {
			t.Fatalf("expected match on oracle_sep40, got %+v", res)
		}
	})
}

// fixtureFns returns Functions() of a golden Wasm, or ok=false if it has no spec.
func fixtureFns(t *testing.T, name string) ([]sepmeta.FnSig, bool) {
	t.Helper()
	w, err := fs.ReadFile(os.DirFS("../../testdata/wasm"), name)
	if err != nil {
		t.Fatal(err)
	}
	secs, err := sepmeta.ReadCustomSections(w, []string{sepmeta.SectionSpec}, sepmeta.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	s, ok := secs[sepmeta.SectionSpec]
	if !ok {
		return nil, false
	}
	spec, err := sepmeta.DecodeSpec(s, sepmeta.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	return sepmeta.Functions(spec), true
}

func fixtureEvents(t *testing.T, name string) ([]sepmeta.EventSig, bool) {
	t.Helper()
	w, err := fs.ReadFile(os.DirFS("../../testdata/wasm"), name)
	if err != nil {
		t.Fatal(err)
	}
	secs, err := sepmeta.ReadCustomSections(w, []string{sepmeta.SectionSpec}, sepmeta.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	s, ok := secs[sepmeta.SectionSpec]
	if !ok {
		return nil, false
	}
	spec, err := sepmeta.DecodeSpec(s, sepmeta.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	return sepmeta.Events(spec), true
}

func TestMatchEventsFixtures(t *testing.T) {
	r := sep41(t)
	m := Matcher{}

	t.Run("token_full_sep.wasm has all required events", func(t *testing.T) {
		events, ok := fixtureEvents(t, "token_full_sep.wasm")
		if !ok {
			t.Fatal("no spec")
		}
		res := m.MatchEvents(events, r)
		if res == nil {
			t.Fatal("expected non-nil event result")
		}
		if res.Status != StatusMatch || res.OKCount != 4 || len(res.Missing) != 0 || len(res.Mismatched) != 0 {
			t.Fatalf("got status=%v ok=%d missing=%v mismatched=%v", res.Status, res.OKCount, res.Missing, res.Mismatched)
		}
	})

	t.Run("token_partial.wasm has missing event", func(t *testing.T) {
		events, ok := fixtureEvents(t, "token_partial.wasm")
		if !ok {
			t.Fatal("no spec")
		}
		res := m.MatchEvents(events, r)
		if res == nil {
			t.Fatal("expected non-nil event result")
		}
		if res.Status != StatusPartial || res.OKCount != 3 {
			t.Fatalf("got status=%v ok=%d", res.Status, res.OKCount)
		}
		if len(res.Missing) != 1 || res.Missing[0] != "burn" {
			t.Fatalf("expected missing [burn], got %v", res.Missing)
		}
	})

	t.Run("nft_sep50.wasm has mismatched event types", func(t *testing.T) {
		events, ok := fixtureEvents(t, "nft_sep50.wasm")
		if !ok {
			t.Fatal("no spec")
		}
		res := m.MatchEvents(events, r)
		if res == nil {
			t.Fatal("expected non-nil event result")
		}
		if len(res.Mismatched) == 0 {
			t.Fatal("expected mismatched events for nft_sep50 against sep41")
		}
		foundTransferMismatch := false
		for _, mm := range res.Mismatched {
			if mm.Name == "transfer" && mm.Reason == "types" {
				foundTransferMismatch = true
				break
			}
		}
		if !foundTransferMismatch {
			t.Fatalf("expected transfer mismatch with reason types, got %v", res.Mismatched)
		}
	})
}

func TestMatchFixtures(t *testing.T) {
	r := sep41(t)
	tests := []struct {
		fixture    string
		status     Status
		ok         int
		missing    []string
		mismatched []string
		variantTo  string
	}{
		{"token_full_sep.wasm", StatusMatch, 10, []string{}, nil, "MuxedAddress"},
		{"token_full_legacy.wasm", StatusMatch, 10, []string{}, nil, "Address"},
		{"token_partial.wasm", StatusPartial, 8, []string{"burn", "burn_from"}, nil, "MuxedAddress"},
		{"not_token.wasm", StatusMismatch, 0, []string{"allowance", "approve", "balance", "burn", "burn_from", "decimals", "name", "symbol", "transfer", "transfer_from"}, nil, ""},
		{"multi_sep.wasm", StatusMismatch, 1, []string{"allowance", "approve", "balance", "burn", "burn_from", "name", "symbol", "transfer", "transfer_from"}, nil, ""},
		{"no_meta.wasm", StatusMismatch, 0, []string{"allowance", "approve", "balance", "burn", "burn_from", "decimals", "name", "symbol", "transfer", "transfer_from"}, nil, ""},
		// SEP-56 requires the vault's shares to be a SEP-41 token; it declares 41,56.
		{"vault_sep56.wasm", StatusMatch, 10, []string{}, nil, "MuxedAddress"},
		// Every parameter renamed, every type correct: names are never compared.
		{"token_renamed_params.wasm", StatusMatch, 10, []string{}, nil, "MuxedAddress"},
	}
	for _, tt := range tests {
		t.Run(tt.fixture+" is "+string(tt.status), func(t *testing.T) {
			fns, ok := fixtureFns(t, tt.fixture)
			if !ok {
				t.Fatal("fixture has no spec")
			}
			got := Match(fns, r)
			if got.Status != tt.status || got.OKCount != tt.ok || got.RequiredCount != 10 {
				t.Fatalf("status %s ok %d/%d, want %s %d/10", got.Status, got.OKCount, got.RequiredCount, tt.status, tt.ok)
			}
			if !reflect.DeepEqual(got.Missing, tt.missing) {
				t.Errorf("missing = %v, want %v", got.Missing, tt.missing)
			}
			if len(got.Mismatched) != 0 {
				t.Errorf("mismatched = %+v, want none", got.Mismatched)
			}
			if v := got.MatchedVariants["transfer.inputs[1]"]; v != tt.variantTo {
				t.Errorf("transfer.inputs[1] variant = %q, want %q", v, tt.variantTo)
			}
			if got.RulesetVersion != "sep41-v0.5.2" || got.SEP != 41 {
				t.Errorf("result carries %d/%s", got.SEP, got.RulesetVersion)
			}
		})
	}
}

// TestMatchNegativeFixtures checks the real-Wasm evidence for the matcher
// rules in CLAUDE.md §5.7: each fixture differs from a SEP-41 match in exactly
// one way (testdata/contracts/README.md), so exactly one function fails.
func TestMatchNegativeFixtures(t *testing.T) {
	r := sep41(t)
	sig := func(in []string, out ...string) Signature {
		if out == nil {
			out = []string{}
		}
		return Signature{Inputs: in, Outputs: out}
	}
	tests := []struct {
		fixture   string
		want      Mismatch
		variantTo string
	}{
		{
			"token_wrong_output.wasm",
			Mismatch{Fn: "balance", Reason: "types", Expected: sig([]string{"Address"}, "i128"), Actual: sig([]string{"Address"}, "u128")},
			"MuxedAddress",
		},
		{
			// transfer is the function with the alternative, so no variant is recorded.
			"token_swapped_args.wasm",
			Mismatch{Fn: "transfer", Reason: "types", Expected: sig([]string{"Address", "MuxedAddress", "i128"}), Actual: sig([]string{"Address", "i128", "MuxedAddress"})},
			"",
		},
		{
			// Two spec entries named balance: one correct, one -> u64. Neither is
			// trusted. Actual is the first entry in spec order, the correct one,
			// which shows the duplicate alone makes it fail.
			"token_duplicate_fn.wasm",
			Mismatch{Fn: "balance", Reason: "duplicate", Expected: sig([]string{"Address"}, "i128"), Actual: sig([]string{"Address"}, "i128")},
			"MuxedAddress",
		},
	}
	for _, tt := range tests {
		t.Run(tt.fixture+" is partial with one "+tt.want.Reason+" mismatch on "+tt.want.Fn, func(t *testing.T) {
			fns, ok := fixtureFns(t, tt.fixture)
			if !ok {
				t.Fatal("fixture has no spec")
			}
			got := Match(fns, r)
			if got.Status != StatusPartial || got.OKCount != 9 || got.RequiredCount != 10 {
				t.Fatalf("status %s ok %d/%d, want partial 9/10", got.Status, got.OKCount, got.RequiredCount)
			}
			if len(got.Missing) != 0 {
				t.Errorf("missing = %v, want none", got.Missing)
			}
			if want := []Mismatch{tt.want}; !reflect.DeepEqual(got.Mismatched, want) {
				t.Errorf("mismatched = %+v\nwant %+v", got.Mismatched, want)
			}
			if v := got.MatchedVariants["transfer.inputs[1]"]; v != tt.variantTo {
				t.Errorf("transfer.inputs[1] variant = %q, want %q", v, tt.variantTo)
			}
		})
	}
}

// TestRenamedParamsFixtureHasDifferentNames proves the renamed fixture's
// match is evidence that names are ignored: its spec really does carry
// names that differ from SEP-41's.
func TestRenamedParamsFixtureHasDifferentNames(t *testing.T) {
	names := func(fixture string) map[string][]string {
		w, err := fs.ReadFile(os.DirFS("../../testdata/wasm"), fixture)
		if err != nil {
			t.Fatal(err)
		}
		secs, err := sepmeta.ReadCustomSections(w, []string{sepmeta.SectionSpec}, sepmeta.DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		spec, err := sepmeta.DecodeSpec(secs[sepmeta.SectionSpec], sepmeta.DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		out := map[string][]string{}
		for _, e := range spec {
			if f, ok := e.GetFunctionV0(); ok {
				for _, in := range f.Inputs {
					out[string(f.Name)] = append(out[string(f.Name)], in.Name)
				}
			}
		}
		return out
	}
	renamed, original := names("token_renamed_params.wasm"), names("token_full_sep.wasm")
	if got, want := renamed["transfer"], []string{"sender", "recipient", "value"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("transfer parameter names = %v, want %v", got, want)
	}
	for _, f := range []string{"allowance", "approve", "balance", "transfer", "transfer_from", "burn", "burn_from"} {
		if reflect.DeepEqual(renamed[f], original[f]) {
			t.Errorf("%s keeps the SEP-41 names %v", f, original[f])
		}
	}
}

// TestMatchNFTFixtures runs the SEP-50 fixtures through the matcher with a
// rule written in this test from the SEP-50 v0.1.0 trait (TokenID = Balance
// = u32, as the fixtures use). It is not rules/sep-0050.json, which is a
// separate issue; it only shows the partial variant really is partial.
func TestMatchNFTFixtures(t *testing.T) {
	u32 := []string{"u32"}
	addr := []string{"Address"}
	r := RuleFile{
		SEP: 50, RulesetVersion: "sep50-v0.1.0", Source: "test-only rule from SEP-50 v0.1.0, not a shipped rule file",
		Required: []FnRule{
			{Fn: "balance", Inputs: [][]string{addr}, Output: u32},
			{Fn: "owner_of", Inputs: [][]string{u32}, Output: addr},
			{Fn: "transfer", Inputs: [][]string{addr, addr, u32}, Output: []string{}},
			{Fn: "transfer_from", Inputs: [][]string{addr, addr, addr, u32}, Output: []string{}},
			{Fn: "approve", Inputs: [][]string{addr, addr, u32, u32}, Output: []string{}},
			{Fn: "approve_for_all", Inputs: [][]string{addr, addr, u32}, Output: []string{}},
			{Fn: "get_approved", Inputs: [][]string{u32}, Output: []string{"Option<Address>"}},
			{Fn: "is_approved_for_all", Inputs: [][]string{addr, addr}, Output: []string{"bool"}},
			{Fn: "name", Inputs: [][]string{}, Output: []string{"String"}},
			{Fn: "symbol", Inputs: [][]string{}, Output: []string{"String"}},
			{Fn: "token_uri", Inputs: [][]string{u32}, Output: []string{"String"}},
		},
		Optional: []FnRule{},
	}
	tests := []struct {
		fixture string
		status  Status
		ok      int
		missing []string
	}{
		{"nft_sep50.wasm", StatusMatch, 11, []string{}},
		{"nft_sep50_partial.wasm", StatusPartial, 10, []string{"approve_for_all"}},
	}
	for _, tt := range tests {
		t.Run(tt.fixture+" is "+string(tt.status), func(t *testing.T) {
			fns, ok := fixtureFns(t, tt.fixture)
			if !ok {
				t.Fatal("fixture has no spec")
			}
			got := Match(fns, r)
			if got.Status != tt.status || got.OKCount != tt.ok || got.RequiredCount != 11 {
				t.Fatalf("status %s ok %d/%d, want %s %d/11", got.Status, got.OKCount, got.RequiredCount, tt.status, tt.ok)
			}
			if !reflect.DeepEqual(got.Missing, tt.missing) || len(got.Mismatched) != 0 {
				t.Fatalf("missing %v mismatched %+v, want missing %v and none mismatched", got.Missing, got.Mismatched, tt.missing)
			}
		})
	}
}

func fn(name string, in []string, out ...string) sepmeta.FnSig {
	if in == nil {
		in = []string{}
	}
	if out == nil {
		out = []string{}
	}
	return sepmeta.FnSig{Name: name, Inputs: in, Outputs: out}
}

// fullToken returns a spec satisfying every SEP-41 rule.
func fullToken() []sepmeta.FnSig {
	return []sepmeta.FnSig{
		fn("allowance", []string{"Address", "Address"}, "i128"),
		fn("approve", []string{"Address", "Address", "i128", "u32"}),
		fn("balance", []string{"Address"}, "i128"),
		fn("transfer", []string{"Address", "MuxedAddress", "i128"}),
		fn("transfer_from", []string{"Address", "Address", "Address", "i128"}),
		fn("burn", []string{"Address", "i128"}),
		fn("burn_from", []string{"Address", "Address", "i128"}),
		fn("decimals", nil, "u32"),
		fn("name", nil, "String"),
		fn("symbol", nil, "String"),
	}
}

func without(fns []sepmeta.FnSig, names ...string) []sepmeta.FnSig {
	drop := map[string]bool{}
	for _, n := range names {
		drop[n] = true
	}
	var out []sepmeta.FnSig
	for _, f := range fns {
		if !drop[f.Name] {
			out = append(out, f)
		}
	}
	return out
}

func TestMatchRules(t *testing.T) {
	r := sep41(t)
	replace := func(f sepmeta.FnSig) []sepmeta.FnSig { return append(without(fullToken(), f.Name), f) }
	tests := []struct {
		name       string
		fns        []sepmeta.FnSig
		matcher    Matcher
		wantStatus Status
		wantOK     int
		wantMis    []Mismatch
	}{
		{"extra functions are ignored", append(fullToken(), fn("mint", []string{"Address", "i128"})), Matcher{}, StatusMatch, 10, nil},
		{"5 of 10 is partial at the default threshold", without(fullToken(), "burn", "burn_from", "approve", "allowance", "transfer_from"), Matcher{}, StatusPartial, 5, nil},
		{"4 of 10 is mismatch at the default threshold", without(fullToken(), "burn", "burn_from", "approve", "allowance", "transfer_from", "name"), Matcher{}, StatusMismatch, 4, nil},
		{"8 of 10 is mismatch at threshold 0.9", without(fullToken(), "burn", "burn_from"), Matcher{PartialThreshold: 0.9}, StatusMismatch, 8, nil},
		{"none present is mismatch", nil, Matcher{}, StatusMismatch, 0, nil},
		{
			"swapped parameter order is mismatched",
			replace(fn("approve", []string{"Address", "Address", "u32", "i128"})), Matcher{}, StatusPartial, 9,
			[]Mismatch{{Fn: "approve", Reason: "types", Expected: Signature{[]string{"Address", "Address", "i128", "u32"}, []string{}}, Actual: Signature{[]string{"Address", "Address", "u32", "i128"}, []string{}}}},
		},
		{
			"wrong output type is mismatched",
			replace(fn("balance", []string{"Address"}, "u128")), Matcher{}, StatusPartial, 9,
			[]Mismatch{{Fn: "balance", Reason: "types", Expected: Signature{[]string{"Address"}, []string{"i128"}}, Actual: Signature{[]string{"Address"}, []string{"u128"}}}},
		},
		{
			"missing output is mismatched",
			replace(fn("decimals", nil)), Matcher{}, StatusPartial, 9,
			[]Mismatch{{Fn: "decimals", Reason: "types", Expected: Signature{[]string{}, []string{"u32"}}, Actual: Signature{[]string{}, []string{}}}},
		},
		{
			"extra parameter is mismatched",
			replace(fn("burn", []string{"Address", "i128", "u32"})), Matcher{}, StatusPartial, 9,
			[]Mismatch{{Fn: "burn", Reason: "types", Expected: Signature{[]string{"Address", "i128"}, []string{}}, Actual: Signature{[]string{"Address", "i128", "u32"}, []string{}}}},
		},
		{
			"type outside the accepted set is mismatched",
			replace(fn("transfer", []string{"Address", "String", "i128"})), Matcher{}, StatusPartial, 9,
			[]Mismatch{{Fn: "transfer", Reason: "types", Expected: Signature{[]string{"Address", "MuxedAddress", "i128"}, []string{}}, Actual: Signature{[]string{"Address", "String", "i128"}, []string{}}}},
		},
		{
			"a duplicated name is mismatched, not ok",
			append(fullToken(), fn("balance", []string{"Address"}, "i128")), Matcher{}, StatusPartial, 9,
			[]Mismatch{{Fn: "balance", Reason: "duplicate", Expected: Signature{[]string{"Address"}, []string{"i128"}}, Actual: Signature{[]string{"Address"}, []string{"i128"}}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.matcher.Match(tt.fns, r)
			if got.Status != tt.wantStatus || got.OKCount != tt.wantOK {
				t.Fatalf("status %s ok %d, want %s %d", got.Status, got.OKCount, tt.wantStatus, tt.wantOK)
			}
			want := tt.wantMis
			if want == nil {
				want = []Mismatch{}
			}
			if !reflect.DeepEqual(got.Mismatched, want) {
				t.Fatalf("mismatched = %+v\nwant %+v", got.Mismatched, want)
			}
		})
	}
}

func TestOptionalFunctions(t *testing.T) {
	r := RuleFile{
		SEP: 9, RulesetVersion: "sep9-v1.0.0", Source: "test rule file, not a real SEP",
		Required: []FnRule{{Fn: "a", Inputs: [][]string{}, Output: []string{"u32"}}},
		Optional: []FnRule{{Fn: "b", Inputs: [][]string{{"u32"}}, Output: []string{}}},
	}
	t.Run("absent optional does not affect status or missing", func(t *testing.T) {
		got := Match([]sepmeta.FnSig{fn("a", nil, "u32")}, r)
		if got.Status != StatusMatch || len(got.Missing) != 0 {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("wrong optional is listed but status still match", func(t *testing.T) {
		got := Match([]sepmeta.FnSig{fn("a", nil, "u32"), fn("b", []string{"i32"})}, r)
		if got.Status != StatusMatch || len(got.Mismatched) != 1 || !got.Mismatched[0].Optional {
			t.Fatalf("got %+v", got)
		}
	})
}

func TestNoSpec(t *testing.T) {
	got := NoSpec(sep41(t))
	if got.Status != StatusNoSpec || got.OKCount != 0 || got.RequiredCount != 10 || got.Missing == nil || got.MatchedVariants == nil {
		t.Fatalf("got %+v", got)
	}
}

func TestParseRuleFileRejects(t *testing.T) {
	good := `{"sep":41,"ruleset_version":"sep41-v0.5.2","source":"a source long enough to pass","required":[{"fn":"x","inputs":[["u32"]],"output":[]}],"optional":[]}`
	tests := []struct{ name, body string }{
		{"unknown field", strings.Replace(good, `"optional":[]`, `"optional":[],"extra":1`, 1)},
		{"trailing data", good + `{}`},
		{"sep zero", strings.Replace(good, `"sep":41`, `"sep":0`, 1)},
		{"bad ruleset_version", strings.Replace(good, `sep41-v0.5.2`, `v1`, 1)},
		{"short source", strings.Replace(good, `a source long enough to pass`, `x`, 1)},
		{"empty required", strings.Replace(good, `[{"fn":"x","inputs":[["u32"]],"output":[]}]`, `[]`, 1)},
		{"missing optional", strings.Replace(good, `,"optional":[]`, ``, 1)},
		{"bad function name", strings.Replace(good, `"fn":"x"`, `"fn":"has space"`, 1)},
		{"position accepting nothing", strings.Replace(good, `[["u32"]]`, `[[]]`, 1)},
		{"repeated accepted type", strings.Replace(good, `[["u32"]]`, `[["u32","u32"]]`, 1)},
		{"invalid type name", strings.Replace(good, `[["u32"]]`, `[["u 32"]]`, 1)},
		{"two outputs", strings.Replace(good, `"output":[]`, `"output":["u32","u32"]`, 1)},
		{"missing inputs", strings.Replace(good, `"inputs":[["u32"]],`, ``, 1)},
		{"duplicate function", strings.Replace(good, `"optional":[]`, `"optional":[{"fn":"x","inputs":[],"output":[]}]`, 1)},
		{"bad udt name", strings.Replace(good, `"optional":[]`, `"optional":[],"types":{"bad name!":{"kind":"struct","fields":[["u32"]]}}`, 1)},
		{"unknown udt kind", strings.Replace(good, `"optional":[]`, `"optional":[],"types":{"Foo":{"kind":"unknown"}}`, 1)},
		{"udt field accepts nothing", strings.Replace(good, `"optional":[]`, `"optional":[],"types":{"Foo":{"kind":"struct","fields":[[]]}}`, 1)},
		{"unknown event data_format", strings.Replace(good, `"optional":[]`, `"optional":[],"events":[{"name":"e","topics":[],"data":[["u32"]],"data_format":"tuple"}]`, 1)},
		{"single-value event with two data", strings.Replace(good, `"optional":[]`, `"optional":[],"events":[{"name":"e","topics":[],"data":[["u32"],["u32"]],"data_format":"single-value"}]`, 1)},
		{"udt field invalid type", strings.Replace(good, `"optional":[]`, `"optional":[],"types":{"Foo":{"kind":"struct","fields":[["invalid type!"]]}}`, 1)},
		{"udt case invalid type", strings.Replace(good, `"optional":[]`, `"optional":[],"types":{"Foo":{"kind":"union","cases":[["invalid type!"]]}}`, 1)},
		{"bad event name", strings.Replace(good, `"optional":[]`, `"optional":[],"events":[{"name":"bad event!","topics":[],"data":[]}]`, 1)},
		{"duplicate event", strings.Replace(good, `"optional":[]`, `"optional":[],"events":[{"name":"ev","topics":[],"data":[]},{"name":"ev","topics":[],"data":[]}]`, 1)},
		{"event topic accepting nothing", strings.Replace(good, `"optional":[]`, `"optional":[],"events":[{"name":"ev","topics":[[]],"data":[]}]`, 1)},
		{"event data invalid type", strings.Replace(good, `"optional":[]`, `"optional":[],"events":[{"name":"ev","topics":[],"data":[["bad type!"]]}]`, 1)},
	}
	if _, err := ParseRuleFile([]byte(good)); err != nil {
		t.Fatalf("baseline rule rejected: %v", err)
	}
	for _, tt := range tests {
		t.Run("rejects "+tt.name, func(t *testing.T) {
			if _, err := ParseRuleFile([]byte(tt.body)); !errors.Is(err, ErrInvalidRules) {
				t.Fatalf("err = %v, want ErrInvalidRules", err)
			}
		})
	}
}

// fullNFT returns a spec satisfying every SEP-50 rule, using u64 for TokenID/Balance.
func fullNFT() []sepmeta.FnSig {
	return []sepmeta.FnSig{
		fn("balance", []string{"Address"}, "u64"),
		fn("owner_of", []string{"u64"}, "Address"),
		fn("transfer", []string{"Address", "Address", "u64"}),
		fn("transfer_from", []string{"Address", "Address", "Address", "u64"}),
		fn("approve", []string{"Address", "Address", "u64", "u32"}),
		fn("approve_for_all", []string{"Address", "Address", "u32"}),
		fn("get_approved", []string{"u64"}, "Option<Address>"),
		fn("is_approved_for_all", []string{"Address", "Address"}, "bool"),
		fn("name", nil, "String"),
		fn("symbol", nil, "String"),
		fn("token_uri", []string{"u64"}, "String"),
	}
}

// fullVault returns a spec satisfying every SEP-56 rule (SEP-41 base + vault functions).
func fullVault() []sepmeta.FnSig {
	return []sepmeta.FnSig{
		fn("allowance", []string{"Address", "Address"}, "i128"),
		fn("approve", []string{"Address", "Address", "i128", "u32"}),
		fn("balance", []string{"Address"}, "i128"),
		fn("transfer", []string{"Address", "MuxedAddress", "i128"}),
		fn("transfer_from", []string{"Address", "Address", "Address", "i128"}),
		fn("burn", []string{"Address", "i128"}),
		fn("burn_from", []string{"Address", "Address", "i128"}),
		fn("decimals", nil, "u32"),
		fn("name", nil, "String"),
		fn("symbol", nil, "String"),
		fn("total_supply", nil, "i128"),
		fn("query_asset", nil, "Address"),
		fn("total_assets", nil, "i128"),
		fn("convert_to_shares", []string{"i128"}, "i128"),
		fn("convert_to_assets", []string{"i128"}, "i128"),
		fn("max_deposit", []string{"Address"}, "i128"),
		fn("preview_deposit", []string{"i128"}, "i128"),
		fn("deposit", []string{"i128", "Address", "Address", "Address"}, "i128"),
		fn("max_mint", []string{"Address"}, "i128"),
		fn("preview_mint", []string{"i128"}, "i128"),
		fn("mint", []string{"i128", "Address", "Address", "Address"}, "i128"),
		fn("max_withdraw", []string{"Address"}, "i128"),
		fn("preview_withdraw", []string{"i128"}, "i128"),
		fn("withdraw", []string{"i128", "Address", "Address", "Address"}, "i128"),
		fn("max_redeem", []string{"Address"}, "i128"),
		fn("preview_redeem", []string{"i128"}, "i128"),
		fn("redeem", []string{"i128", "Address", "Address", "Address"}, "i128"),
	}
}

func TestMatchSEP50Rules(t *testing.T) {
	r := loadRule(t, 50)
	if len(r.Required) != 11 {
		t.Fatalf("SEP-50 required count = %d, want 11", len(r.Required))
	}
	t.Run("full NFT is match", func(t *testing.T) {
		got := Match(fullNFT(), r)
		if got.Status != StatusMatch || got.OKCount != 11 {
			t.Fatalf("status %s ok %d, want match 11", got.Status, got.OKCount)
		}
	})
	t.Run("u32 TokenID as input also matches", func(t *testing.T) {
		fns := fullNFT()
		for i, f := range fns {
			for j, in := range f.Inputs {
				if in == "u64" {
					fns[i].Inputs[j] = "u32"
				}
			}
			// Do not change balance output: rule file specifies u64 output.
		}
		got := Match(fns, r)
		if got.Status != StatusMatch || got.OKCount != 11 {
			t.Fatalf("u32 input variant: status %s ok %d, want match 11", got.Status, got.OKCount)
		}
	})
	t.Run("missing 6 of 11 is mismatch", func(t *testing.T) {
		got := Match(without(fullNFT(), "approve", "approve_for_all", "get_approved", "is_approved_for_all", "token_uri", "transfer_from"), r)
		if got.Status != StatusMismatch || got.OKCount != 5 {
			t.Fatalf("status %s ok %d, want mismatch 5", got.Status, got.OKCount)
		}
	})
	t.Run("missing 5 of 11 is partial", func(t *testing.T) {
		got := Match(without(fullNFT(), "approve", "approve_for_all", "get_approved", "is_approved_for_all", "token_uri"), r)
		if got.Status != StatusPartial || got.OKCount != 6 {
			t.Fatalf("status %s ok %d, want partial 6", got.Status, got.OKCount)
		}
	})
	t.Run("wrong output on balance is mismatched", func(t *testing.T) {
		fns := append(without(fullNFT(), "balance"), fn("balance", []string{"Address"}, "i128"))
		got := Match(fns, r)
		if got.Status != StatusPartial || got.OKCount != 10 || len(got.Mismatched) != 1 {
			t.Fatalf("status %s ok %d mis %d, want partial 10 1-mismatch", got.Status, got.OKCount, len(got.Mismatched))
		}
	})
	t.Run("ruleset version and SEP carried", func(t *testing.T) {
		got := Match(fullNFT(), r)
		if got.RulesetVersion != "sep50-v0.2.0" || got.SEP != 50 {
			t.Errorf("result carries %d/%s", got.SEP, got.RulesetVersion)
		}
	})
}

func TestMatchSEP56Rules(t *testing.T) {
	r := loadRule(t, 56)
	if len(r.Required) != 27 {
		t.Fatalf("SEP-56 required count = %d, want 27", len(r.Required))
	}
	t.Run("full vault is match", func(t *testing.T) {
		got := Match(fullVault(), r)
		if got.Status != StatusMatch || got.OKCount != 27 {
			t.Fatalf("status %s ok %d, want match 27", got.Status, got.OKCount)
		}
	})
	t.Run("transfer.to Address also matches", func(t *testing.T) {
		fns := fullVault()
		for i, f := range fns {
			if f.Name == "transfer" && len(f.Inputs) > 1 && f.Inputs[1] == "MuxedAddress" {
				fns[i].Inputs[1] = "Address"
			}
		}
		got := Match(fns, r)
		if got.Status != StatusMatch || got.OKCount != 27 {
			t.Fatalf("Address variant: status %s ok %d, want match 27", got.Status, got.OKCount)
		}
	})
	t.Run("missing vault functions only is partial", func(t *testing.T) {
		got := Match(without(fullVault(), "total_supply", "query_asset", "total_assets",
			"convert_to_shares", "convert_to_assets", "max_deposit", "preview_deposit",
			"deposit", "max_mint", "preview_mint", "mint", "max_withdraw", "preview_withdraw"), r)
		if got.Status != StatusPartial || got.OKCount != 14 {
			t.Fatalf("status %s ok %d, want partial 14", got.Status, got.OKCount)
		}
	})
	t.Run("empty spec is mismatch", func(t *testing.T) {
		got := Match(nil, r)
		if got.Status != StatusMismatch || got.OKCount != 0 {
			t.Fatalf("status %s ok %d, want mismatch 0", got.Status, got.OKCount)
		}
	})
	t.Run("ruleset version and SEP carried", func(t *testing.T) {
		got := Match(fullVault(), r)
		if got.RulesetVersion != "sep56-v0.1.2-r1" || got.SEP != 56 {
			t.Errorf("result carries %d/%s", got.SEP, got.RulesetVersion)
		}
	})
}

// authorizer returns the SEP-61 Trustline Authorizer interface: the three
// functions the Specification requires of every Authorizer and the two reads
// it says the contract SHOULD add.
func authorizer() []sepmeta.FnSig {
	return []sepmeta.FnSig{
		fn("authorize_trustline", []string{"Address"}, "Result<void,udt:Error>"),
		fn("is_eligible", []string{"Address"}, "bool"),
		fn("is_authorized", []string{"Address"}, "bool"),
		fn("is_paused", nil, "bool"),
		fn("sac", nil, "Address"),
	}
}

func TestMatchSEP61Rules(t *testing.T) {
	r := loadRule(t, 61)
	if len(r.Required) != 3 || len(r.Optional) != 2 {
		t.Fatalf("SEP-61 required/optional = %d/%d, want 3/2", len(r.Required), len(r.Optional))
	}
	if r.RulesetVersion != "sep61-v0.0.1" {
		t.Fatalf("ruleset version %q", r.RulesetVersion)
	}
	t.Run("full authorizer is match", func(t *testing.T) {
		got := Match(authorizer(), r)
		if got.Status != StatusMatch || got.OKCount != 3 || got.SEP != 61 {
			t.Fatalf("status %s ok %d sep %d, want match 3 61", got.Status, got.OKCount, got.SEP)
		}
	})
	t.Run("optional reads may be absent", func(t *testing.T) {
		got := Match(without(authorizer(), "is_paused", "sac"), r)
		if got.Status != StatusMatch || got.OKCount != 3 {
			t.Fatalf("status %s ok %d, want match 3", got.Status, got.OKCount)
		}
	})
	t.Run("missing is_eligible is partial", func(t *testing.T) {
		got := Match(without(authorizer(), "is_eligible"), r)
		if got.Status != StatusPartial || got.OKCount != 2 || len(got.Missing) != 1 || got.Missing[0] != "is_eligible" {
			t.Fatalf("status %s ok %d missing %v, want partial 2 [is_eligible]", got.Status, got.OKCount, got.Missing)
		}
	})
	t.Run("an untyped authorize_trustline is a mismatch of that function", func(t *testing.T) {
		fns := without(authorizer(), "authorize_trustline")
		fns = append(fns, fn("authorize_trustline", []string{"Address"}))
		got := Match(fns, r)
		if got.Status != StatusPartial || got.OKCount != 2 || len(got.Mismatched) != 1 {
			t.Fatalf("status %s ok %d mismatched %v, want partial 2 with one mismatch", got.Status, got.OKCount, got.Mismatched)
		}
	})
	t.Run("a SEP-41 token is a mismatch", func(t *testing.T) {
		got := Match(fullVault(), r)
		if got.Status != StatusMismatch || got.OKCount != 0 {
			t.Fatalf("status %s ok %d, want mismatch 0", got.Status, got.OKCount)
		}
	})
	t.Run("empty spec is mismatch", func(t *testing.T) {
		got := Match(nil, r)
		if got.Status != StatusMismatch || got.OKCount != 0 {
			t.Fatalf("status %s ok %d, want mismatch 0", got.Status, got.OKCount)
		}
	})
}

func TestLoadRules(t *testing.T) {
	body := func(sep string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte(`{"sep":` + sep + `,"ruleset_version":"sep` + sep + `-v1.0.0","source":"a source long enough to pass","required":[{"fn":"x","inputs":[],"output":[]}],"optional":[]}`)}
	}
	t.Run("repository rules all load", func(t *testing.T) {
		rules, err := LoadRules(os.DirFS("../../rules"))
		if err != nil || len(rules) == 0 {
			t.Fatalf("rules %d, err %v", len(rules), err)
		}
	})
	t.Run("sorted by SEP", func(t *testing.T) {
		rules, err := LoadRules(fstest.MapFS{"sep-0050.json": body("50"), "sep-0040.json": body("40")})
		if err != nil || rules[0].SEP != 40 || rules[1].SEP != 50 {
			t.Fatalf("got %v, %v", rules, err)
		}
	})
	t.Run("file name must match its sep", func(t *testing.T) {
		if _, err := LoadRules(fstest.MapFS{"sep-0041.json": body("40")}); !errors.Is(err, ErrInvalidRules) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("unexpected file name is rejected", func(t *testing.T) {
		if _, err := LoadRules(fstest.MapFS{"sep-41.json": body("41")}); !errors.Is(err, ErrInvalidRules) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestExtraFunctionsAndCoverageOnFixtures(t *testing.T) {
	rule := sep41(t)

	t.Run("token_full_sep extra and coverage", func(t *testing.T) {
		fns, ok := fixtureFns(t, "token_full_sep.wasm")
		if !ok {
			t.Fatal("expected spec in token_full_sep.wasm")
		}
		res := Match(fns, rule)
		if res.Status != StatusMatch {
			t.Fatalf("status = %v, want %v", res.Status, StatusMatch)
		}
		wantExtra := []string{"mint", "upgrade", "__constructor"}
		if !reflect.DeepEqual(res.Extra, wantExtra) {
			t.Fatalf("extra = %v, want %v", res.Extra, wantExtra)
		}
		wantCoverage := Coverage{RequiredOK: 10, OptionalOK: 0, Extra: 3}
		if res.Coverage != wantCoverage {
			t.Fatalf("coverage = %+v, want %+v", res.Coverage, wantCoverage)
		}
	})

	t.Run("token_partial extra and coverage", func(t *testing.T) {
		fns, ok := fixtureFns(t, "token_partial.wasm")
		if !ok {
			t.Fatal("expected spec in token_partial.wasm")
		}
		res := Match(fns, rule)
		if res.Status != StatusPartial {
			t.Fatalf("status = %v, want %v", res.Status, StatusPartial)
		}
		wantExtra := []string{"mint", "upgrade", "__constructor"}
		if !reflect.DeepEqual(res.Extra, wantExtra) {
			t.Fatalf("extra = %v, want %v", res.Extra, wantExtra)
		}
		wantCoverage := Coverage{RequiredOK: 8, OptionalOK: 0, Extra: 3}
		if res.Coverage != wantCoverage {
			t.Fatalf("coverage = %+v, want %+v", res.Coverage, wantCoverage)
		}
	})

	t.Run("not_token extra and coverage", func(t *testing.T) {
		fns, ok := fixtureFns(t, "not_token.wasm")
		if !ok {
			t.Fatal("expected spec in not_token.wasm")
		}
		res := Match(fns, rule)
		if res.Status != StatusMismatch {
			t.Fatalf("status = %v, want %v", res.Status, StatusMismatch)
		}
		wantExtra := []string{"add", "hello", "version"}
		if !reflect.DeepEqual(res.Extra, wantExtra) {
			t.Fatalf("extra = %v, want %v", res.Extra, wantExtra)
		}
		wantCoverage := Coverage{RequiredOK: 0, OptionalOK: 0, Extra: 3}
		if res.Coverage != wantCoverage {
			t.Fatalf("coverage = %+v, want %+v", res.Coverage, wantCoverage)
		}
	})
}

func sep40(t *testing.T) RuleFile {
	t.Helper()
	rules, err := LoadRules(os.DirFS("../../rules"))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rules {
		if r.SEP == 40 {
			return r
		}
	}
	t.Fatal("no sep-0040.json")
	return RuleFile{}
}

// fullOracle returns a spec satisfying every SEP-40 rule.
func fullOracle() []sepmeta.FnSig {
	return []sepmeta.FnSig{
		fn("base", nil, "udt:Asset"),
		fn("assets", nil, "Vec<udt:Asset>"),
		fn("decimals", nil, "u32"),
		fn("resolution", nil, "u32"),
		fn("price", []string{"udt:Asset", "u64"}, "Option<udt:PriceData>"),
		fn("prices", []string{"udt:Asset", "u32"}, "Option<Vec<udt:PriceData>>"),
		fn("lastprice", []string{"udt:Asset"}, "Option<udt:PriceData>"),
	}
}

func TestSEP40Match(t *testing.T) {
	r := sep40(t)
	if r.RulesetVersion != "sep40-v0.1.0" || r.SEP != 40 {
		t.Fatalf("unexpected rule: sep=%d version=%s", r.SEP, r.RulesetVersion)
	}
	t.Run("full oracle matches", func(t *testing.T) {
		got := Match(fullOracle(), r)
		if got.Status != StatusMatch || got.OKCount != 7 || got.RequiredCount != 7 {
			t.Fatalf("status %s ok %d/%d, want match 7/7", got.Status, got.OKCount, got.RequiredCount)
		}
		if len(got.Missing) != 0 {
			t.Errorf("unexpected missing: %v", got.Missing)
		}
	})
	t.Run("non-oracle (sep-41 token) mismatches", func(t *testing.T) {
		got := Match(fullToken(), r)
		if got.Status != StatusMismatch {
			t.Fatalf("status %s, want mismatch", got.Status)
		}
		if got.OKCount != 1 {
			t.Fatalf("ok %d, want 1 (decimals)", got.OKCount)
		}
	})
	t.Run("missing lastprice is partial", func(t *testing.T) {
		got := Match(without(fullOracle(), "lastprice"), r)
		if got.Status != StatusPartial {
			t.Fatalf("status %s, want partial", got.Status)
		}
		if got.OKCount != 6 {
			t.Fatalf("ok %d, want 6", got.OKCount)
		}
	})
	t.Run("empty spec is mismatch", func(t *testing.T) {
		got := Match(nil, r)
		if got.Status != StatusMismatch || got.OKCount != 0 {
			t.Fatalf("status %s ok %d, want mismatch 0", got.Status, got.OKCount)
		}
	})
}

// TestMatchEventsSEP50And56 is #320's match and mismatch for each rule file
// that gained events: SEP-50 0.2.0 and SEP-56 0.1.2.
func TestMatchEventsSEP50And56(t *testing.T) {
	m := Matcher{}
	type mm struct{ name, reason string }
	tests := []struct {
		fixture    string
		sep        int
		status     Status
		ok         int
		missing    []string
		mismatched []mm
	}{
		// Every 0.2.0 event, in 0.2.0's layouts.
		{"nft_sep50_v2.wasm", 50, StatusMatch, 6, []string{}, []mm{}},
		// The 0.1.0 reading: approve and approve_for_all have the right types
		// but vec data where 0.2.0 has a map, and the two metadata events
		// did not exist yet.
		{"nft_sep50.wasm", 50, StatusMismatch, 2, []string{"batch_metadata", "metadata"},
			[]mm{{"approve", "data_format"}, {"approve_for_all", "data_format"}}},
		{"vault_sep56.wasm", 56, StatusMatch, 2, []string{}, []mm{}},
		// deposit lacks the from topic; withdraw has the types in a vec.
		{"vault_sep56_bad_events.wasm", 56, StatusMismatch, 0, []string{},
			[]mm{{"deposit", "types"}, {"withdraw", "data_format"}}},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s against SEP-%d is %s", tt.fixture, tt.sep, tt.status), func(t *testing.T) {
			events, ok := fixtureEvents(t, tt.fixture)
			if !ok {
				t.Fatal("no spec")
			}
			res := m.MatchEvents(events, loadRule(t, tt.sep))
			if res == nil {
				t.Fatal("no event result")
			}
			var got []mm
			for _, x := range res.Mismatched {
				got = append(got, mm{x.Name, x.Reason})
			}
			if got == nil {
				got = []mm{}
			}
			if res.Status != tt.status || res.OKCount != tt.ok ||
				!reflect.DeepEqual(res.Missing, tt.missing) || !reflect.DeepEqual(got, tt.mismatched) {
				t.Fatalf("status %s ok %d/%d missing %v mismatched %v; want %s %d missing %v mismatched %v",
					res.Status, res.OKCount, res.RequiredCount, res.Missing, got, tt.status, tt.ok, tt.missing, tt.mismatched)
			}
		})
	}
}

func TestEventDataFormatOnlyCheckedWhenSet(t *testing.T) {
	sig := sepmeta.EventSig{Name: "e", Topics: []string{"Address"}, Data: []string{"i128"}, Format: "vec"}
	tests := []struct {
		name   string
		rule   EventRule
		reason string
	}{
		{"no data_format: types alone decide", EventRule{Name: "e", Topics: [][]string{{"Address"}}, Data: [][]string{{"i128"}}}, ""},
		{"same data_format", EventRule{Name: "e", Topics: [][]string{{"Address"}}, Data: [][]string{{"i128"}}, DataFormat: "vec"}, ""},
		{"other data_format", EventRule{Name: "e", Topics: [][]string{{"Address"}}, Data: [][]string{{"i128"}}, DataFormat: "map"}, "data_format"},
		{"wrong types win over format", EventRule{Name: "e", Topics: [][]string{{"Address"}}, Data: [][]string{{"u32"}}, DataFormat: "map"}, "types"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := eventMisfit(tt.rule, sig); got != tt.reason {
				t.Fatalf("eventMisfit = %q, want %q", got, tt.reason)
			}
		})
	}
}
