package apiref

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readRepoFile(t *testing.T, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", rel)) // #nosec G304 -- fixed repository paths
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestReferenceIsCurrent is the CI check: the reference section committed
// in docs/api.md must be exactly what docs/openapi.yaml renders to.
func TestReferenceIsCurrent(t *testing.T) {
	page := string(readRepoFile(t, "docs/api.md"))
	want, err := Update(page, readRepoFile(t, "docs/openapi.yaml"))
	if err != nil {
		t.Fatalf("%v; fix docs/openapi.yaml, then run make api-reference", err)
	}
	if page != want {
		t.Fatal("docs/api.md's reference section is stale; run make api-reference")
	}
}

// TestUpdateKeepsHandWrittenText checks that regenerating touches only the
// text between the markers: the introduction, the real testnet captures and
// the fixture snapshots stay byte for byte.
func TestUpdateKeepsHandWrittenText(t *testing.T) {
	page := string(readRepoFile(t, "docs/api.md"))
	stale := strings.Replace(page, "### `GET /v1/health`", "### `GET /v1/health` (edited by hand)", 1)
	if stale == page {
		t.Fatal("docs/api.md has no generated GET /v1/health heading to edit")
	}
	got, err := Update(stale, readRepoFile(t, "docs/openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if got != page {
		t.Error("Update did not restore the generated section")
	}
	before, _, _ := strings.Cut(page, Begin)
	_, after, _ := strings.Cut(page, End)
	for _, kept := range []string{"## Real testnet captures", "<!-- BEGIN fixture snapshots", "## Python client example"} {
		if !strings.Contains(after, kept) {
			t.Errorf("%q is not after the generated section any more", kept)
		}
	}
	if !strings.HasPrefix(before, "# HTTP API\n") || !strings.Contains(before, "## Queries and pagination") {
		t.Error("the hand-written introduction is not before the generated section")
	}
}

func TestSplice(t *testing.T) {
	tests := []struct {
		name, page, want, wantErr string
	}{
		{name: "replaces between markers", page: "intro\n" + Begin + "\nold\n" + End + "\nafter\n", want: "intro\n" + Begin + "\nNEW\n" + End + "\nafter\n"},
		{name: "missing begin", page: "x\n" + End, wantErr: "lacks the generated reference markers"},
		{name: "missing end", page: Begin + "\nx", wantErr: "lacks the generated reference markers"},
		{name: "end before begin", page: End + "\n" + Begin, wantErr: "begin before end"},
		{name: "duplicate markers", page: Begin + End + Begin + End, wantErr: "once each"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := splice(tt.page, "NEW\n")
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("splice error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("splice = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRender_RejectsBrokenSpecs(t *testing.T) {
	const okComponents = `
components:
  schemas:
    Error:
      type: object
      properties:
        error:
          type: object
          properties:
            code:
              type: string
              enum: [bad]
`
	tests := []struct {
		name, spec, wantErr string
	}{
		{"not YAML", "a: {b}\n", "flow mappings"},
		{"top level is a list", "- a\n", "top level is not a mapping"},
		{"no paths", "openapi: 3.1.0\n" + okComponents, "no paths"},
		{"operation without responses", "paths:\n  /x:\n    get:\n      summary: s\n" + okComponents, "GET /x: no responses"},
		{"remote $ref", "paths:\n  /x:\n    get:\n      responses:\n        \"200\":\n          $ref: \"other.yaml#/r\"\n" + okComponents, "is not local"},
		{"dangling $ref", "paths:\n  /x:\n    get:\n      responses:\n        \"200\":\n          $ref: \"#/components/responses/Nope\"\n" + okComponents, "points nowhere"},
		{"no schemas", "paths:\n  /x:\n    get:\n      responses:\n        \"200\":\n          description: ok\n", "no components.schemas"},
		{"no error codes", "paths:\n  /x:\n    get:\n      responses:\n        \"200\":\n          description: ok\ncomponents:\n  schemas:\n    A:\n      type: string\n", "no error.code enum"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Render([]byte(tt.spec))
			if err == nil {
				t.Fatalf("Render = %q, want an error containing %q", got, tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestTypeOf(t *testing.T) {
	const spec = `
components:
  schemas:
    Plain:
      type: object
    Nullable:
      type: ["object", "null"]
`
	root, err := parseYAML([]byte(spec))
	if err != nil {
		t.Fatal(err)
	}
	r := &renderer{spec: root.(*yamlMap)}
	tests := []struct {
		name, schema string
		detail       bool
		want         string
	}{
		{"missing schema", "", false, "any"},
		{"ref", `$ref: "#/components/schemas/Plain"`, false, "`Plain`"},
		{"ref to a nullable schema", `$ref: "#/components/schemas/Nullable"`, false, "`Nullable` or null"},
		{"oneOf with null", "oneOf:\n  - $ref: \"#/components/schemas/Plain\"\n  - type: \"null\"", false, "`Plain` or null"},
		{"allOf", "allOf:\n  - $ref: \"#/components/schemas/Plain\"", false, "object"},
		{"nullable string", `type: ["string", "null"]`, false, "string or null"},
		{"two types", `type: ["string", "integer"]`, false, "string or integer"},
		{"no type", "description: x", false, "any"},
		{"array of refs", "type: array\nitems:\n  $ref: \"#/components/schemas/Plain\"", false, "array of `Plain`"},
		{"map", "type: object\nadditionalProperties:\n  type: integer", false, "object of integer"},
		{"format", "type: integer\nformat: int64", false, "integer (int64)"},
		{"enum", "type: string\nenum: [a, b]", false, "string: `a`, `b`"},
		{"range and default", "type: integer\nminimum: 1\nmaximum: 500\ndefault: 50", true, "integer; 1 to 500; default `50`"},
		{"lower bound only", "type: integer\nminimum: 0", true, "integer; at least 0"},
		{"upper bound only", "type: integer\nmaximum: 9", true, "integer; at most 9"},
		{"pattern and example", "type: string\npattern: \"^a$\"\nexample: \"a\"", true, "string; pattern `^a$`; example `a`"},
		{"detail off hides bounds", "type: integer\nminimum: 1", false, "integer"},
		{"boolean default", "type: boolean\ndefault: false", true, "boolean; default `false`"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var s *yamlMap
			if tt.schema != "" {
				v, err := parseYAML([]byte(tt.schema))
				if err != nil {
					t.Fatal(err)
				}
				s = v.(*yamlMap)
			}
			if got := r.typeOf(s, tt.detail); got != tt.want {
				t.Errorf("typeOf = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCell(t *testing.T) {
	if got := cell("a | b\n  c"); got != `a \| b c` {
		t.Errorf("cell = %q", got)
	}
}
