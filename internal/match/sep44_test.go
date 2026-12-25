package match

import (
	"slices"
	"testing"

	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
)

// memoToken is a SEP-41 token that also has SEP-44's transfer_memo. The
// signature is the one in the SEP-44 text: from, to, amount, memo.
func memoToken() []sepmeta.FnSig {
	return append(fullToken(), fn("transfer_memo", []string{"Address", "Address", "i128", "u64"}))
}

// TestSEP44 covers the three contracts the rule file has to tell apart: one
// that implements SEP-41 and SEP-44, one that implements only part of them,
// and a SEP-41 token without transfer_memo. They are built from signatures;
// TestSEP44Fixtures runs the same three cases on golden Wasm.
func TestSEP44(t *testing.T) {
	rf := loadRule(t, 44)
	if !slices.Equal(rf.Requires, []int{41}) {
		t.Fatalf("SEP-44 requires %v, want [41]", rf.Requires)
	}
	m := Matcher{}.WithRules([]RuleFile{sep41(t), rf})
	tests := []struct {
		name        string
		fns         []sepmeta.FnSig
		wantStatus  Status
		wantOK      int
		wantMissing []string
	}{
		{"SEP-41 token with transfer_memo matches", memoToken(), StatusMatch, 11, []string{}},
		{"a SEP-41 only token is partial: transfer_memo is missing", fullToken(), StatusPartial, 10, []string{"transfer_memo"}},
		{"transfer_memo without the SEP-41 functions it requires is a mismatch", []sepmeta.FnSig{fn("transfer_memo", []string{"Address", "Address", "i128", "u64"})}, StatusMismatch, 1, nil},
		{"a SEP-41 token missing burn is partial", without(memoToken(), "burn"), StatusPartial, 10, []string{"burn"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := m.Match(tc.fns, rf)
			if res.Status != tc.wantStatus || res.OKCount != tc.wantOK {
				t.Fatalf("got %s ok=%d missing=%v, want %s ok=%d", res.Status, res.OKCount, res.Missing, tc.wantStatus, tc.wantOK)
			}
			if tc.wantMissing != nil && !slices.Equal(res.Missing, tc.wantMissing) {
				t.Errorf("missing = %v, want %v", res.Missing, tc.wantMissing)
			}
		})
	}
	t.Run("a wrong memo type is mismatched, not missing", func(t *testing.T) {
		fns := append(fullToken(), fn("transfer_memo", []string{"Address", "Address", "i128", "String"}))
		res := m.Match(fns, rf)
		if res.Status != StatusPartial || len(res.Mismatched) != 1 || res.Mismatched[0].Fn != "transfer_memo" {
			t.Errorf("got %s mismatched=%v", res.Status, res.Mismatched)
		}
	})
	t.Run("the SEP-41 rule file alone says nothing about memos", func(t *testing.T) {
		if res := m.Match(memoToken(), sep41(t)); res.Status != StatusMatch {
			t.Errorf("SEP-41 against a memo token = %s", res.Status)
		}
	})
}

// TestSEP44Fixtures runs the rule file on the golden Wasm built from
// testdata/contracts: token_memo_sep44 (SEP-41 plus transfer_memo, declaring
// sep=41,44), token_full_sep (SEP-41 only) and token_partial (SEP-41 without
// burn and burn_from, so partial for SEP-41 as well).
func TestSEP44Fixtures(t *testing.T) {
	rf := loadRule(t, 44)
	m := Matcher{}.WithRules([]RuleFile{sep41(t), rf})
	tests := []struct {
		fixture     string
		wantStatus  Status
		wantOK      int
		wantMissing []string
	}{
		{"token_memo_sep44.wasm", StatusMatch, 11, []string{}},
		{"token_full_sep.wasm", StatusPartial, 10, []string{"transfer_memo"}},
		{"token_partial.wasm", StatusPartial, 8, []string{"burn", "burn_from", "transfer_memo"}},
	}
	for _, tc := range tests {
		t.Run(tc.fixture, func(t *testing.T) {
			fns, ok := fixtureFns(t, tc.fixture)
			if !ok {
				t.Fatal("fixture has no spec")
			}
			res := m.Match(fns, rf)
			if res.Status != tc.wantStatus || res.OKCount != tc.wantOK || !slices.Equal(res.Missing, tc.wantMissing) {
				t.Fatalf("got %s ok=%d missing=%v mismatched=%v, want %s ok=%d missing=%v",
					res.Status, res.OKCount, res.Missing, res.Mismatched, tc.wantStatus, tc.wantOK, tc.wantMissing)
			}
		})
	}
}
