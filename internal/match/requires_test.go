package match

import (
	"slices"
	"testing"

	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
)

// A composite rule: a SEP of its own with one required function, which
// requires SEP-41. The property tests in property_test.go found both
// regressions below; these pin them with the real SEP-41 rule file.
func compositeRule(t *testing.T) RuleFile {
	t.Helper()
	return RuleFile{
		SEP:            900001,
		RulesetVersion: "sep900001-v0.1.0",
		Source:         "regression example for #314 in requires_test.go",
		Required:       []FnRule{{Fn: "vault_total", Inputs: [][]string{}, Output: []string{"i128"}}},
		Optional:       []FnRule{},
		Requires:       []int{41},
	}
}

// TestMatchRequiresCountsEveryRequiredFunction: with SEP-41 loaded, all
// ten of its required functions count toward required_count, so a Wasm
// implementing both interfaces in full matches. Before the fix
// required_count was 1 + 1 while ok_count reached 1 + 10, and a complete
// implementation came out partial — and deleting one required SEP-41
// function then raised it to match.
func TestMatchRequiresCountsEveryRequiredFunction(t *testing.T) {
	r := compositeRule(t)
	m := Matcher{Rulesets: map[int]RuleFile{41: sep41(t)}}
	full := append(fullToken(), fn("vault_total", nil, "i128"))

	tests := []struct {
		name        string
		fns         []sepmeta.FnSig
		wantStatus  Status
		wantOK      int
		wantMissing []string
	}{
		{"both interfaces complete is a match", full, StatusMatch, 11, []string{}},
		{"one sep-41 function missing is partial, not match", without(full, "burn"), StatusPartial, 10, []string{"burn"}},
		{"own function missing is partial", without(full, "vault_total"), StatusPartial, 10, []string{"vault_total"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := m.Match(tc.fns, r)
			if res.RequiredCount != 11 {
				t.Errorf("required_count = %d, want 11 (1 own + 10 SEP-41)", res.RequiredCount)
			}
			if res.Status != tc.wantStatus || res.OKCount != tc.wantOK || !slices.Equal(res.Missing, tc.wantMissing) {
				t.Errorf("got %s ok=%d missing=%v, want %s ok=%d missing=%v",
					res.Status, res.OKCount, res.Missing, tc.wantStatus, tc.wantOK, tc.wantMissing)
			}
		})
	}
}

// TestMatchRequiresWithoutTheRuleFileIsMissing: a required SEP whose rule
// file is not loaded cannot be checked, so it is one missing requirement
// named "sep-N" and the contract cannot match. Before the fix a nil
// Rulesets — what the indexer's Matcher has — counted the requirement in
// required_count but never listed it, so ok_count != required_count -
// missing - mismatched and nothing said why the status fell short.
func TestMatchRequiresWithoutTheRuleFileIsMissing(t *testing.T) {
	r := compositeRule(t)
	full := append(fullToken(), fn("vault_total", nil, "i128"))
	for _, tc := range []struct {
		name string
		m    Matcher
	}{
		{"nil rulesets", Matcher{}},
		{"empty rulesets", Matcher{Rulesets: map[int]RuleFile{}}},
		{"another sep loaded", Matcher{Rulesets: map[int]RuleFile{40: loadRule(t, 40)}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := tc.m.Match(full, r)
			if res.RequiredCount != 2 || res.OKCount != 1 || !slices.Equal(res.Missing, []string{"sep-41"}) {
				t.Errorf("got required_count=%d ok=%d missing=%v, want 2, 1, [sep-41]", res.RequiredCount, res.OKCount, res.Missing)
			}
			if res.Status == StatusMatch {
				t.Error("matched although SEP-41 could not be checked")
			}
			// SEP-41's functions are unknown here, so they are extra.
			if !slices.Contains(res.Extra, "transfer") {
				t.Errorf("extra = %v, want SEP-41's functions listed as extra when its rule file is not loaded", res.Extra)
			}
		})
	}
}
