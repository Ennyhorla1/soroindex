package match

import (
	"encoding/json"
	"io/fs"
	"strings"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/jsonschema"
	"github.com/Soroban-CII/soroindex/rules"
)

// compileRuleSchema compiles rules/schema.json. Compile fails on any
// keyword internal/jsonschema does not implement, so this is also the
// test that fails if the schema starts using one.
func compileRuleSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	raw, err := fs.ReadFile(rules.FS, "schema.json")
	if err != nil {
		t.Fatalf("read rules/schema.json: %v", err)
	}
	s, err := jsonschema.Compile(raw)
	if err != nil {
		t.Fatalf("rules/schema.json uses something internal/jsonschema cannot enforce; extend the validator (and its tests) before relying on it: %v", err)
	}
	return s
}

// TestRuleFilesMatchSchema validates every rule file and history file
// against rules/schema.json, the same set make rules-check passes to
// check-jsonschema, so a rule-file change that breaks the schema fails go
// test without Python installed.
func TestRuleFilesMatchSchema(t *testing.T) {
	s := compileRuleSchema(t)

	var files []string
	for _, pattern := range []string{"sep-*.json", "history/*.json"} {
		matches, err := fs.Glob(rules.FS, pattern)
		if err != nil {
			t.Fatalf("glob %s: %v", pattern, err)
		}
		if len(matches) == 0 {
			t.Fatalf("no files match rules/%s; the embed pattern and this test have drifted", pattern)
		}
		files = append(files, matches...)
	}

	for _, name := range files {
		t.Run(name, func(t *testing.T) {
			raw, err := fs.ReadFile(rules.FS, name)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			errs, err := s.ValidateJSON(raw)
			if err != nil {
				t.Fatalf("rules/%s is not JSON: %v", name, err)
			}
			for _, e := range errs {
				t.Errorf("rules/%s: %v", name, e)
			}
		})
	}
}

// TestRuleSchemaRejectsInvalidRuleFiles starts from a real rule file,
// breaks one thing, and checks the error names the field that broke.
func TestRuleSchemaRejectsInvalidRuleFiles(t *testing.T) {
	s := compileRuleSchema(t)
	base, err := fs.ReadFile(rules.FS, "sep-0041.json")
	if err != nil {
		t.Fatalf("read rules/sep-0041.json: %v", err)
	}

	fn0 := func(doc map[string]any) map[string]any {
		return doc["required"].([]any)[0].(map[string]any)
	}

	tests := []struct {
		name   string
		mutate func(doc map[string]any)
		// want is "instance path: message fragment" for the one error
		// expected.
		want string
	}{
		{"missing sep", func(d map[string]any) { delete(d, "sep") },
			`(root): missing required property "sep"`},
		{"sep is a string", func(d map[string]any) { d["sep"] = "41" },
			"/sep: is a string, want integer"},
		{"sep is zero", func(d map[string]any) { d["sep"] = json.Number("0") },
			"/sep: 0 is less than the minimum 1"},
		{"sep has seven digits", func(d map[string]any) { d["sep"] = json.Number("1000000") },
			"/sep: 1000000 is greater than the maximum 999999"},
		{"ruleset_version without the sep prefix", func(d map[string]any) { d["ruleset_version"] = "v0.4.0" },
			`/ruleset_version: "v0.4.0" does not match pattern`},
		{"source too short to name its SEP and dates", func(d map[string]any) { d["source"] = "sep-0041.md" },
			"/source: is 11 characters, want at least 20"},
		{"unknown top-level field", func(d map[string]any) { d["notes"] = "typo of a real field" },
			`/notes: property "notes" is not allowed`},
		{"no required functions", func(d map[string]any) { d["required"] = []any{} },
			"/required: has 0 items, want at least 1"},
		{"function name with a hyphen", func(d map[string]any) { fn0(d)["fn"] = "total-supply" },
			`/required/0/fn: "total-supply" does not match pattern`},
		{"function name longer than a Soroban symbol", func(d map[string]any) { fn0(d)["fn"] = strings.Repeat("a", 33) },
			"/required/0/fn: \"" + strings.Repeat("a", 33) + "\" does not match pattern"},
		{"function missing its output", func(d map[string]any) { delete(fn0(d), "output") },
			`/required/0: missing required property "output"`},
		{"unknown field on a function", func(d map[string]any) { fn0(d)["doc"] = "x" },
			`/required/0/doc: property "doc" is not allowed`},
		{"two output types", func(d map[string]any) { fn0(d)["output"] = []any{"i128", "u32"} },
			"/required/0/output: has 2 items, want at most 1"},
		{"input position accepting no type", func(d map[string]any) { fn0(d)["inputs"].([]any)[1] = []any{} },
			"/required/0/inputs/1: has 0 items, want at least 1"},
		{"input position listing a type twice", func(d map[string]any) { fn0(d)["inputs"].([]any)[0] = []any{"Address", "Address"} },
			`/required/0/inputs/0: items 0 and 1 are both "Address"`},
		{"type name with a space", func(d map[string]any) { fn0(d)["inputs"].([]any)[0] = []any{"Option <u32>"} },
			`/required/0/inputs/0/0: "Option <u32>" does not match pattern`},
		{"type name over 200 characters", func(d map[string]any) { fn0(d)["output"] = []any{strings.Repeat("u", 201)} },
			"/required/0/output/0: is 201 characters, want at most 200"},
		{"optional function invalid too", func(d map[string]any) {
			d["optional"] = []any{map[string]any{"fn": "x", "inputs": []any{}, "output": "i128"}}
		}, "/optional/0/output: is a string, want array"},
		{"udt kind outside the enum", func(d map[string]any) {
			d["types"] = map[string]any{"Allowance": map[string]any{"kind": "class"}}
		}, `/types/Allowance/kind: "class" is not one of ["struct","union","enum","error_enum"]`},
		{"udt missing kind", func(d map[string]any) {
			d["types"] = map[string]any{"Allowance": map[string]any{"fields": []any{}}}
		}, `/types/Allowance: missing required property "kind"`},
		{"event missing data", func(d map[string]any) {
			d["events"] = []any{map[string]any{"name": "transfer", "topics": []any{}}}
		}, `/events/0: missing required property "data"`},
		{"event data_format outside the enum", func(d map[string]any) {
			d["events"] = []any{map[string]any{"name": "transfer", "topics": []any{}, "data": []any{}, "data_format": "tuple"}}
		}, `/events/0/data_format: "tuple" is not one of ["single-value","vec","map"]`},
		{"requires a SEP numbered zero", func(d map[string]any) { d["requires"] = []any{json.Number("0")} },
			"/requires/0: 0 is less than the minimum 1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var doc map[string]any
			dec := json.NewDecoder(strings.NewReader(string(base)))
			dec.UseNumber()
			if err := dec.Decode(&doc); err != nil {
				t.Fatalf("decode base: %v", err)
			}
			tt.mutate(doc)
			raw, err := json.Marshal(doc)
			if err != nil {
				t.Fatalf("encode mutated doc: %v", err)
			}

			errs, err := s.ValidateJSON(raw)
			if err != nil {
				t.Fatalf("ValidateJSON: %v", err)
			}
			if len(errs) != 1 {
				t.Fatalf("errors = %v, want exactly one matching %q", errs, tt.want)
			}
			path, msg, _ := strings.Cut(tt.want, ": ")
			got := errs[0].Error()
			if !strings.HasPrefix(got, path+": ") || !strings.Contains(got, msg) {
				t.Errorf("error = %q, want %q", got, tt.want)
			}
		})
	}
}
