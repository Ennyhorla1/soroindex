package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func rulesRun(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(append([]string{"rules"}, args...), &out, &errb)
	return code, out.String(), errb.String()
}

func TestRulesList(t *testing.T) {
	code, out, errs := rulesRun(t, "list", "--json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	var list []ruleListing
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatal(err)
	}
	seen := map[int]ruleListing{}
	for _, l := range list {
		seen[l.SEP] = l
	}
	for _, sep := range []int{41, 44} {
		l, ok := seen[sep]
		if !ok {
			t.Fatalf("SEP-%d is not listed", sep)
		}
		if len(l.SHA256) != 64 || l.RulesetVersion == "" || l.Required == 0 {
			t.Errorf("SEP-%d listing incomplete: %+v", sep, l)
		}
	}
	if len(seen[44].Requires) != 1 || seen[44].Requires[0] != 41 {
		t.Errorf("SEP-44 requires %v, want [41]", seen[44].Requires)
	}
	code, out, _ = rulesRun(t, "list")
	if code != 0 || !strings.Contains(out, "SEP-41  sep41-") || !strings.Contains(out, "sha256: ") {
		t.Errorf("human list = %d %q", code, out)
	}
}

func writeRule(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil { // #nosec G703 -- p is inside t.TempDir()
		t.Fatal(err)
	}
	return p
}

func TestRulesCheck(t *testing.T) {
	t.Run("a shipped file passes", func(t *testing.T) {
		code, out, errs := rulesRun(t, "check", "../../rules/sep-0041.json")
		if code != 0 || !strings.Contains(out, ": ok (SEP-41, ") {
			t.Fatalf("exit %d out %q err %q", code, out, errs)
		}
	})
	t.Run("a defect is reported with its line and exits 1", func(t *testing.T) {
		b, err := os.ReadFile("../../rules/sep-0041.json")
		if err != nil {
			t.Fatal(err)
		}
		bad := strings.Replace(string(b), `"fn": "burn"`, `"fn": "balance"`, 1)
		p := writeRule(t, "sep-0041.json", bad)
		code, out, _ := rulesRun(t, "check", p)
		if code != exitError || !strings.Contains(out, "listed twice") || !strings.Contains(out, "required[") {
			t.Fatalf("exit %d out %q", code, out)
		}
		code, out, _ = rulesRun(t, "check", p, "--json")
		var res ruleCheckResult
		if err := json.Unmarshal([]byte(out), &res); err != nil || code != exitError || res.OK || len(res.Problems) != 1 || res.Problems[0].Line < 1 {
			t.Fatalf("json %d %q %v", code, out, err)
		}
	})
	t.Run("the file name must match its sep", func(t *testing.T) {
		b, _ := os.ReadFile("../../rules/sep-0041.json")
		code, out, _ := rulesRun(t, "check", writeRule(t, "sep-0099.json", string(b)))
		if code != exitError || !strings.Contains(out, "name it sep-0041.json") {
			t.Fatalf("exit %d out %q", code, out)
		}
	})
	t.Run("a requires cycle is reported", func(t *testing.T) {
		b, _ := os.ReadFile("../../rules/sep-0044.json")
		// SEP-41 would have to require SEP-44, which already requires SEP-41.
		c41, _ := os.ReadFile("../../rules/sep-0041.json")
		cyc := strings.Replace(string(c41), `"optional": []`, `"optional": [], "requires": [44]`, 1)
		_ = b
		code, out, _ := rulesRun(t, "check", writeRule(t, "sep-0041.json", cyc))
		if code != exitError || !strings.Contains(out, "cycle") {
			t.Fatalf("exit %d out %q", code, out)
		}
	})
	t.Run("a missing file is bad input", func(t *testing.T) {
		if code, _, _ := rulesRun(t, "check", filepath.Join(t.TempDir(), "nope.json")); code == 0 {
			t.Fatal("exit 0 for a missing file")
		}
	})
}

func TestRulesTry(t *testing.T) {
	code, out, errs := rulesRun(t, "try", "../../rules/sep-0041.json", "../../testdata/wasm/token_full_sep.wasm", "--json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	var res ruleTryResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	if res.Match == nil || res.Match.SEP != 41 || res.Match.Status != "match" {
		t.Fatalf("verdict %+v, want SEP-41 match", res.Match)
	}
	// The same candidate against a partial token gives the API's verdict.
	_, out, _ = rulesRun(t, "try", "../../rules/sep-0041.json", "../../testdata/wasm/token_partial.wasm")
	if !strings.Contains(out, "Inferred SEP-41: partial") {
		t.Errorf("partial token output %q", out)
	}
	// A candidate that is edited changes the verdict: drop the burn rules.
	b, _ := os.ReadFile("../../rules/sep-0041.json")
	var rf map[string]any
	if err := json.Unmarshal(b, &rf); err != nil {
		t.Fatal(err)
	}
	var kept []any
	for _, r := range rf["required"].([]any) {
		if fn := r.(map[string]any)["fn"]; fn != "burn" && fn != "burn_from" {
			kept = append(kept, r)
		}
	}
	rf["required"] = kept
	rf["ruleset_version"] = "sep41-v0.5.3"
	nb, _ := json.Marshal(rf)
	_, out, _ = rulesRun(t, "try", writeRule(t, "sep-0041.json", string(nb)), "../../testdata/wasm/token_partial.wasm")
	if !strings.Contains(out, "Inferred SEP-41: match (sep41-v0.5.3)") {
		t.Errorf("edited candidate output %q", out)
	}
	// An invalid candidate is not tried.
	code, _, errs = rulesRun(t, "try", writeRule(t, "sep-0041.json", `{}`), "../../testdata/wasm/token_partial.wasm")
	if code != exitError || errs == "" {
		t.Errorf("invalid candidate: exit %d err %q", code, errs)
	}
	if code, _, _ := rulesRun(t, "try", "only-one"); code == 0 {
		t.Error("try with one operand succeeded")
	}
}
