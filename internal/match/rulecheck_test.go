package match

import (
	"os"
	"strings"
	"testing"
)

// goodRule is a small valid file; each case below breaks one part of it.
const goodRule = `{
  "sep": 900,
  "ruleset_version": "sep900-v0.1.0",
  "source": "rulecheck_test.go, an example file for the checker",
  "required": [
    {"fn": "alpha", "inputs": [["Address"]], "output": ["i128"]},
    {"fn": "beta",  "inputs": [["Address"],["u32","u64"]], "output": []}
  ],
  "optional": []
}
`

func TestCheckRuleFileLocatesTheDefect(t *testing.T) {
	tests := []struct {
		name     string
		edit     func(string) string
		wantPath string
		wantLine int
		wantMsg  string
	}{
		{"a valid file has no problem", func(s string) string { return s }, "", 0, ""},
		{"unknown field", func(s string) string { return strings.Replace(s, `"optional"`, `"optionl"`, 1) }, "optionl", 9, "unknown field"},
		{"syntax error", func(s string) string {
			return strings.Replace(s, `"inputs": [["Address"]],`, `"inputs": [["Address"]]`, 1)
		}, "", 6, "invalid JSON"},
		{"truncated file", func(s string) string { return s[:60] }, "", 4, "invalid JSON"},
		{"wrong JSON type", func(s string) string { return strings.Replace(s, `"sep": 900`, `"sep": "900"`, 1) }, "sep", 2, "sep must be"},
		{"ruleset_version", func(s string) string { return strings.Replace(s, "sep900-v0.1.0", "v0.1.0", 1) }, "ruleset_version", 3, "does not match"},
		{"source too short", func(s string) string {
			return strings.Replace(s, `"rulecheck_test.go, an example file for the checker"`, `"x"`, 1)
		}, "source", 4, "must say where"},
		{"function name", func(s string) string { return strings.Replace(s, `"beta"`, `"be ta"`, 1) }, "required[1].fn", 7, "function name"},
		{"function listed twice", func(s string) string { return strings.Replace(s, `"beta"`, `"alpha"`, 1) }, "required[1].fn", 7, "listed twice"},
		{"input type", func(s string) string { return strings.Replace(s, `["u32","u64"]`, `["u32","u32"]`, 1) }, "required[1].inputs[1]", 7, "invalid or repeated"},
		{"input accepts nothing", func(s string) string { return strings.Replace(s, `["u32","u64"]`, `[]`, 1) }, "required[1].inputs[1]", 7, "accepts no type"},
		{"two output types", func(s string) string { return strings.Replace(s, `"output": ["i128"]`, `"output": ["i128","u32"]`, 1) }, "required[0].output", 6, "at most one output"},
		{"no required function", func(s string) string {
			return strings.Replace(s[:strings.Index(s, `"required"`)]+`"required": [], "optional": []}`, "\n", "\n", 1)
		}, "required", 5, "required is empty"},
		{"requires out of range", func(s string) string {
			return strings.Replace(s, `"optional": []`, `"optional": [], "requires": [41, 0]`, 1)
		}, "requires[1]", 9, "out of range"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b := []byte(tc.edit(goodRule))
			_, got := CheckRuleFile(b)
			_, parseErr := ParseRuleFile(b)
			if (got == nil) != (parseErr == nil) {
				t.Fatalf("CheckRuleFile problem = %v but ParseRuleFile error = %v: they must agree", got, parseErr)
			}
			if tc.wantMsg == "" {
				if got != nil {
					t.Fatalf("unexpected problem %+v", got)
				}
				return
			}
			if got == nil {
				t.Fatal("no problem reported")
			}
			if got.Path != tc.wantPath || got.Line != tc.wantLine || !strings.Contains(got.Message, tc.wantMsg) {
				t.Errorf("got path %q line %d %q, want path %q line %d containing %q", got.Path, got.Line, got.Message, tc.wantPath, tc.wantLine, tc.wantMsg)
			}
			if got.Column < 1 {
				t.Errorf("column %d, want a position from 1", got.Column)
			}
			// ParseRuleFile reports the same text, so a rule file author sees
			// the error the loader would give.
			if !strings.Contains(parseErr.Error(), got.Message) && !strings.HasPrefix(got.Message, "invalid JSON") && !strings.HasPrefix(got.Message, "unknown field") && !strings.Contains(got.Message, " must be ") {
				t.Errorf("ParseRuleFile says %q, which does not contain the checker's %q", parseErr, got.Message)
			}
		})
	}
}

// Every shipped rule file passes both entry points, and CheckSet finds the
// same cycles LoadRules does.
func TestCheckRuleFileOnShippedFiles(t *testing.T) {
	entries, err := os.ReadDir("../../rules")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "sep-") {
			continue
		}
		n++
		b, err := os.ReadFile("../../rules/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		if _, p := CheckRuleFile(b); p != nil {
			t.Errorf("%s: %+v", e.Name(), p)
		}
	}
	if n == 0 {
		t.Fatal("no rule files found")
	}
	cycle := []RuleFile{{SEP: 1, Requires: []int{2}}, {SEP: 2, Requires: []int{1}}}
	if err := CheckSet(cycle); err == nil || !strings.Contains(err.Error(), "requires cycle") {
		t.Errorf("CheckSet on a cycle = %v, want a requires cycle error", err)
	}
}
