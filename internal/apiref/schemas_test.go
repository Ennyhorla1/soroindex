package apiref

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

// docs/schemas holds one JSON Schema per API response type (#313); the
// internal/api tests validate every golden snapshot and fuzzed response
// against them. This file keeps them and docs/openapi.yaml from drifting
// apart: every response the OpenAPI document names has a schema file, and
// each file describes the same structure as its OpenAPI component.
//
// "Same structure" means the same types (null included), enums, property
// names, required properties, array items and additionalProperties, with
// every $ref, allOf and nullable oneOf expanded. Annotations (description,
// format) and the value constraints only the JSON Schemas carry (pattern,
// minimum, maximum, minLength) are not compared.

// openAPIDoc parses docs/openapi.yaml into plain JSON values.
func openAPIDoc(t *testing.T) map[string]any {
	t.Helper()
	parsed, err := parseYAML(readRepoFile(t, "docs/openapi.yaml"))
	if err != nil {
		t.Fatalf("parse docs/openapi.yaml: %v", err)
	}
	raw, err := json.Marshal(parsed)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

type schemaFile struct {
	name string // file name
	doc  map[string]any
}

func readSchemaFiles(t *testing.T) []schemaFile {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("..", "..", "docs", "schemas", "*.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no docs/schemas/*.schema.json files")
	}
	sort.Strings(paths)
	var out []schemaFile
	for _, p := range paths {
		raw, err := os.ReadFile(p) // #nosec G304 -- fixed glob of docs/schemas
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		out = append(out, schemaFile{name: filepath.Base(p), doc: doc})
	}
	return out
}

// lookup follows a local JSON Pointer ("#/a/b") within root.
func lookup(root map[string]any, ref string) (map[string]any, error) {
	if !strings.HasPrefix(ref, "#/") {
		return nil, fmt.Errorf("$ref %q is not local", ref)
	}
	var cur any = root
	for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("$ref %q: %q is not inside an object", ref, part)
		}
		cur = m[strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")]
	}
	m, ok := cur.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("$ref %q points to no schema", ref)
	}
	return m, nil
}

// shape is a schema reduced to the structure both documents must agree on.
type shape struct {
	Types      []string          `json:"types,omitempty"`
	Enum       []string          `json:"enum,omitempty"`
	Properties map[string]*shape `json:"properties,omitempty"`
	Required   []string          `json:"required,omitempty"`
	Items      *shape            `json:"items,omitempty"`
	// Additional is the additionalProperties schema; Closed means
	// additionalProperties is false.
	Additional *shape `json:"additionalProperties,omitempty"`
	Closed     bool   `json:"closed,omitempty"`
}

// reduce expands s within root into a shape.
func reduce(root, s map[string]any, depth int) (*shape, error) {
	if depth > 64 {
		return nil, fmt.Errorf("schema nests more than 64 levels; a $ref cycle?")
	}
	if ref, ok := s["$ref"].(string); ok {
		target, err := lookup(root, ref)
		if err != nil {
			return nil, err
		}
		return reduce(root, target, depth+1)
	}
	out := &shape{}
	if all, ok := s["allOf"].([]any); ok {
		for _, part := range all {
			m, ok := part.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("allOf member is not a schema")
			}
			p, err := reduce(root, m, depth+1)
			if err != nil {
				return nil, err
			}
			if err := mergeShape(out, p, false); err != nil {
				return nil, fmt.Errorf("allOf: %w", err)
			}
		}
	}
	if alts, ok := s["oneOf"].([]any); ok {
		// Only the nullable form OpenAPI uses, oneOf [X, {type: null}], is
		// supported: it means X or null.
		for _, alt := range alts {
			m, ok := alt.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("oneOf member is not a schema")
			}
			p, err := reduce(root, m, depth+1)
			if err != nil {
				return nil, err
			}
			if err := mergeShape(out, p, true); err != nil {
				return nil, fmt.Errorf("oneOf: %w", err)
			}
		}
	}
	switch t := s["type"].(type) {
	case string:
		out.Types = append(out.Types, t)
	case []any:
		for _, v := range t {
			out.Types = append(out.Types, fmt.Sprint(v))
		}
	}
	if enum, ok := s["enum"].([]any); ok {
		for _, v := range enum {
			out.Enum = append(out.Enum, fmt.Sprint(v))
		}
	}
	if props, ok := s["properties"].(map[string]any); ok {
		if out.Properties == nil {
			out.Properties = map[string]*shape{}
		}
		for name, v := range props {
			m, ok := v.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("property %s is not a schema", name)
			}
			p, err := reduce(root, m, depth+1)
			if err != nil {
				return nil, fmt.Errorf("property %s: %w", name, err)
			}
			out.Properties[name] = p
		}
	}
	if req, ok := s["required"].([]any); ok {
		for _, v := range req {
			out.Required = append(out.Required, fmt.Sprint(v))
		}
	}
	if items, ok := s["items"].(map[string]any); ok {
		p, err := reduce(root, items, depth+1)
		if err != nil {
			return nil, fmt.Errorf("items: %w", err)
		}
		out.Items = p
	}
	switch a := s["additionalProperties"].(type) {
	case bool:
		out.Closed = !a
	case map[string]any:
		p, err := reduce(root, a, depth+1)
		if err != nil {
			return nil, fmt.Errorf("additionalProperties: %w", err)
		}
		out.Additional = p
	}
	normalize(out)
	return out, nil
}

// mergeShape folds p into out. For allOf the types must agree; for a
// nullable oneOf they are unioned, and at most one member may carry
// structure.
func mergeShape(out, p *shape, union bool) error {
	switch {
	case union:
		out.Types = append(out.Types, p.Types...)
	case len(out.Types) == 0:
		out.Types = p.Types
	case len(p.Types) > 0 && !slices.Equal(out.Types, p.Types):
		return fmt.Errorf("members disagree on type: %v and %v", out.Types, p.Types)
	}
	structured := p.Properties != nil || p.Items != nil || p.Additional != nil || len(p.Enum) > 0
	if union && structured && (out.Properties != nil || out.Items != nil || out.Additional != nil || len(out.Enum) > 0) {
		return fmt.Errorf("more than one member carries structure; only oneOf [X, {type: null}] is supported")
	}
	if p.Properties != nil {
		if out.Properties == nil {
			out.Properties = map[string]*shape{}
		}
		for k, v := range p.Properties {
			out.Properties[k] = v
		}
	}
	out.Required = append(out.Required, p.Required...)
	if p.Items != nil {
		out.Items = p.Items
	}
	if p.Additional != nil {
		out.Additional = p.Additional
	}
	out.Closed = out.Closed || p.Closed
	out.Enum = append(out.Enum, p.Enum...)
	normalize(out)
	return nil
}

func normalize(s *shape) {
	s.Types = sortedUnique(s.Types)
	s.Enum = sortedUnique(s.Enum)
	s.Required = sortedUnique(s.Required)
}

func sortedUnique(v []string) []string {
	if len(v) == 0 {
		return nil
	}
	out := slices.Clone(v)
	slices.Sort(out)
	return slices.Compact(out)
}

// diffShapes lists every structural difference between want (OpenAPI) and
// got (JSON Schema), naming where it is.
func diffShapes(at string, want, got *shape) []string {
	if want == nil || got == nil {
		if want != got {
			return []string{fmt.Sprintf("%s: present in only one document", at)}
		}
		return nil
	}
	var out []string
	if !slices.Equal(want.Types, got.Types) {
		out = append(out, fmt.Sprintf("%s: type %v in openapi.yaml, %v in the JSON Schema", at, want.Types, got.Types))
	}
	if !slices.Equal(want.Enum, got.Enum) {
		out = append(out, fmt.Sprintf("%s: enum %v in openapi.yaml, %v in the JSON Schema", at, want.Enum, got.Enum))
	}
	if !slices.Equal(want.Required, got.Required) {
		out = append(out, fmt.Sprintf("%s: required %v in openapi.yaml, %v in the JSON Schema", at, want.Required, got.Required))
	}
	if want.Closed != got.Closed {
		out = append(out, fmt.Sprintf("%s: additionalProperties false in only one document", at))
	}
	names := map[string]bool{}
	for k := range want.Properties {
		names[k] = true
	}
	for k := range got.Properties {
		names[k] = true
	}
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range names {
			if !yield(k) {
				return
			}
		}
	}) {
		w, g := want.Properties[k], got.Properties[k]
		switch {
		case w == nil:
			out = append(out, fmt.Sprintf("%s.%s: only in the JSON Schema", at, k))
		case g == nil:
			out = append(out, fmt.Sprintf("%s.%s: only in openapi.yaml", at, k))
		default:
			out = append(out, diffShapes(at+"."+k, w, g)...)
		}
	}
	out = append(out, diffShapes(at+"[]", want.Items, got.Items)...)
	out = append(out, diffShapes(at+"{}", want.Additional, got.Additional)...)
	return out
}

// responseComponents names every component docs/openapi.yaml serves as a
// whole response body: each path's 200 content (a oneOf lists several),
// and each reusable error response.
func responseComponents(t *testing.T, doc map[string]any) []string {
	t.Helper()
	names := map[string]bool{}
	var collect func(v any)
	collect = func(v any) {
		m, ok := v.(map[string]any)
		if !ok {
			return
		}
		if ref, ok := m["$ref"].(string); ok && strings.HasPrefix(ref, "#/components/schemas/") {
			names[strings.TrimPrefix(ref, "#/components/schemas/")] = true
			return
		}
		if alts, ok := m["oneOf"].([]any); ok {
			for _, a := range alts {
				collect(a)
			}
		}
	}
	contentSchemas := func(resp any) {
		content, _ := resp.(map[string]any)["content"].(map[string]any)
		for _, media := range content {
			if m, ok := media.(map[string]any); ok {
				collect(m["schema"])
			}
		}
	}
	paths, _ := doc["paths"].(map[string]any)
	for _, item := range paths {
		for _, op := range item.(map[string]any) {
			opMap, ok := op.(map[string]any)
			if !ok {
				continue
			}
			responses, _ := opMap["responses"].(map[string]any)
			if ok200, ok := responses["200"].(map[string]any); ok {
				contentSchemas(ok200)
			}
		}
	}
	components, _ := doc["components"].(map[string]any)
	responses, _ := components["responses"].(map[string]any)
	for _, resp := range responses {
		contentSchemas(resp)
	}
	return slices.Sorted(func(yield func(string) bool) {
		for k := range names {
			if !yield(k) {
				return
			}
		}
	})
}

// TestSchemasMatchOpenAPI is the drift check between docs/schemas and
// docs/openapi.yaml.
func TestSchemasMatchOpenAPI(t *testing.T) {
	doc := openAPIDoc(t)
	files := readSchemaFiles(t)

	byTitle := map[string]schemaFile{}
	for _, f := range files {
		title, _ := f.doc["title"].(string)
		if title == "" {
			t.Errorf("%s has no title naming its OpenAPI component", f.name)
			continue
		}
		if prev, dup := byTitle[title]; dup {
			t.Errorf("%s and %s both claim component %s", prev.name, f.name, title)
		}
		byTitle[title] = f
	}

	for _, name := range responseComponents(t, doc) {
		if _, ok := byTitle[name]; !ok {
			t.Errorf("openapi.yaml serves components.schemas.%s as a response, but no docs/schemas file has title %q", name, name)
		}
	}

	for _, title := range slices.Sorted(func(yield func(string) bool) {
		for k := range byTitle {
			if !yield(k) {
				return
			}
		}
	}) {
		f := byTitle[title]
		t.Run(f.name, func(t *testing.T) {
			component, err := lookup(doc, "#/components/schemas/"+title)
			if err != nil {
				t.Fatalf("title %q names no component in openapi.yaml: %v", title, err)
			}
			want, err := reduce(doc, component, 0)
			if err != nil {
				t.Fatalf("openapi.yaml components.schemas.%s: %v", title, err)
			}
			got, err := reduce(f.doc, f.doc, 0)
			if err != nil {
				t.Fatalf("%s: %v", f.name, err)
			}
			for _, d := range diffShapes(title, want, got) {
				t.Error(d)
			}
		})
	}
}

// TestReduceExpandsOpenAPIForms pins the expansion rules the drift check
// relies on, so a change to them cannot quietly make every comparison pass.
func TestReduceExpandsOpenAPIForms(t *testing.T) {
	root := map[string]any{"components": map[string]any{"schemas": map[string]any{
		"Inner": map[string]any{"type": "object", "required": []any{"a"}, "properties": map[string]any{"a": map[string]any{"type": "string"}}},
	}}}
	tests := []struct {
		name string
		a, b map[string]any
		same bool
	}{
		{"nullable oneOf equals a type union",
			map[string]any{"oneOf": []any{map[string]any{"$ref": "#/components/schemas/Inner"}, map[string]any{"type": "null"}}},
			map[string]any{"type": []any{"object", "null"}, "required": []any{"a"}, "properties": map[string]any{"a": map[string]any{"type": "string"}}},
			true},
		{"allOf merges properties and required",
			map[string]any{"allOf": []any{map[string]any{"$ref": "#/components/schemas/Inner"},
				map[string]any{"type": "object", "required": []any{"b"}, "properties": map[string]any{"b": map[string]any{"type": "integer"}}}}},
			map[string]any{"type": "object", "required": []any{"b", "a"}, "properties": map[string]any{
				"a": map[string]any{"type": "string"}, "b": map[string]any{"type": "integer"}}},
			true},
		{"a missing property differs",
			map[string]any{"$ref": "#/components/schemas/Inner"},
			map[string]any{"type": "object", "required": []any{"a"}, "properties": map[string]any{}},
			false},
		{"an optional property differs from a required one",
			map[string]any{"$ref": "#/components/schemas/Inner"},
			map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"type": "string"}}},
			false},
		{"nullability differs",
			map[string]any{"type": "string"},
			map[string]any{"type": []any{"string", "null"}},
			false},
		{"annotations and value constraints are ignored",
			map[string]any{"type": "string", "description": "x", "format": "date-time"},
			map[string]any{"type": "string", "pattern": "^C", "minLength": json.Number("1")},
			true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a, err := reduce(root, tc.a, 0)
			if err != nil {
				t.Fatal(err)
			}
			b, err := reduce(root, tc.b, 0)
			if err != nil {
				t.Fatal(err)
			}
			if diffs := diffShapes("x", a, b); (len(diffs) == 0) != tc.same {
				t.Errorf("same = %v, want %v; diffs: %v", len(diffs) == 0, tc.same, diffs)
			}
		})
	}
}
