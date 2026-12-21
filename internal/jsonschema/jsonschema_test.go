package jsonschema

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestCompile_RejectsWhatItCannotEnforce(t *testing.T) {
	tests := []struct {
		name    string
		schema  string
		wantErr error
		// wantIn must appear in the message: usually the location, so a
		// schema author can find the keyword.
		wantIn string
	}{
		{"unsupported keyword at the root", `{"oneOf":[{"type":"string"}]}`, errUnsupported, `"oneOf" at "/oneOf"`},
		{"unsupported keyword deep in properties", `{"properties":{"a":{"items":{"format":"date"}}}}`, errUnsupported, `"format" at "/properties/a/items/format"`},
		{"unsupported keyword in an unreferenced $defs entry", `{"$defs":{"x":{"const":1}}}`, errUnsupported, `"/$defs/x/const"`},
		{"remote $ref", `{"$ref":"https://example.com/s.json"}`, errUnsupported, "not a local JSON Pointer"},
		{"dangling $ref", `{"$ref":"#/$defs/missing"}`, errInvalidSchema, `"#/$defs/missing" points nowhere`},
		{"$ref through a non-container", `{"title":"t","$ref":"#/title/x"}`, errInvalidSchema, "points nowhere"},
		{"$ref with a bad array index", `{"enum":[1],"$ref":"#/enum/7"}`, errInvalidSchema, "points nowhere"},
		{"$ref not a string", `{"$ref":1}`, errInvalidSchema, `"/$ref" is an integer, want a string`},
		{"nested $id", `{"properties":{"a":{"$id":"x"}}}`, errUnsupported, "only the root schema may set $id"},
		{"root $id not a string", `{"$id":1}`, errInvalidSchema, `"/$id"`},
		{"older draft", `{"$schema":"http://json-schema.org/draft-07/schema#"}`, errUnsupported, "draft/2020-12"},
		{"tuple-form items", `{"items":[{"type":"string"}]}`, errUnsupported, "pre-2020-12 tuple form"},
		{"pattern RE2 cannot compile", `{"pattern":"^(?=a)"}`, errUnsupported, `pattern at "/pattern"`},
		{"pattern not a string", `{"pattern":5}`, errInvalidSchema, `"/pattern"`},
		{"negative minItems", `{"minItems":-1}`, errInvalidSchema, "want a non-negative integer"},
		{"fractional maxLength", `{"maxLength":1.5}`, errInvalidSchema, "want a non-negative integer"},
		{"string minLength", `{"minLength":"3"}`, errInvalidSchema, "want a non-negative integer"},
		{"huge maxItems", `{"maxItems":99999999999999999999}`, errInvalidSchema, "want a non-negative integer"},
		{"unknown type name", `{"type":"int"}`, errInvalidSchema, `unknown type "int"`},
		{"type not a string", `{"type":5}`, errInvalidSchema, "a string or an array of strings"},
		{"type array with a non-string", `{"type":["string",5]}`, errInvalidSchema, "a string or an array of strings"},
		{"subschema not an object", `{"properties":{"a":5}}`, errInvalidSchema, `schema at "/properties/a" is an integer`},
		{"properties not an object", `{"properties":[]}`, errInvalidSchema, `"/properties" is an array`},
		{"$defs not an object", `{"$defs":true}`, errInvalidSchema, `"/$defs" is a boolean`},
		{"enum not an array", `{"enum":"a"}`, errInvalidSchema, `"/enum" is a string`},
		{"required not an array", `{"required":"a"}`, errInvalidSchema, "an array of strings"},
		{"required with a non-string", `{"required":["a",1]}`, errInvalidSchema, "an array of strings"},
		{"description not a string", `{"description":null}`, errInvalidSchema, `"/description" is null`},
		{"uniqueItems not a boolean", `{"uniqueItems":"yes"}`, errInvalidSchema, "want a boolean"},
		{"minimum not a number", `{"minimum":"1"}`, errInvalidSchema, "want a number"},
		{"additionalProperties not a schema", `{"additionalProperties":"no"}`, errInvalidSchema, `"/additionalProperties" is a string`},
		{"not JSON", `{`, errInvalidSchema, "decode JSON"},
		{"trailing data", `{} {}`, errInvalidSchema, "trailing data"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := Compile([]byte(tt.schema))
			if err == nil {
				t.Fatalf("Compile(%s) = %v, want an error", tt.schema, s)
			}
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("error = %v, want errors.Is %v", err, tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantIn) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantIn)
			}
		})
	}
}

// testSchema uses every supported keyword at least once.
const testSchema = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "$id": "https://example.com/test.json",
  "$comment": "exercise every keyword",
  "title": "t",
  "description": "d",
  "type": "object",
  "additionalProperties": false,
  "required": ["name", "count"],
  "properties": {
    "name":  { "type": "string", "minLength": 2, "maxLength": 4, "pattern": "^[a-z]+$" },
    "count": { "type": "integer", "minimum": 1, "maximum": 10 },
    "ratio": { "type": ["number", "null"], "minimum": 0.5 },
    "flag":  { "type": "boolean" },
    "kind":  { "enum": ["a", 1, null, {"k": [1]}] },
    "tags":  { "type": "array", "minItems": 1, "maxItems": 3, "uniqueItems": true, "items": { "$ref": "#/$defs/tag" } },
    "meta":  { "type": "object", "additionalProperties": { "$ref": "#/$defs/tag" } },
    "any":   true,
    "never": false,
    "self":  { "$ref": "#" },
    "slash": { "properties": { "a/b": { "type": "string" }, "c~d": { "type": "string" } } }
  },
  "$defs": {
    "tag": { "type": "string", "pattern": "^#" }
  }
}`

func TestValidate(t *testing.T) {
	s, err := Compile([]byte(testSchema))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}

	tests := []struct {
		name string
		doc  string
		// want lists each expected error as "path: message fragment", in
		// the order Validate returns them.
		want []string
	}{
		{"minimal valid document", `{"name":"ab","count":1}`, nil},
		{"every property valid", `{"name":"abcd","count":10,"ratio":0.5,"flag":true,"kind":{"k":[1.0]},"tags":["#a","#b"],"meta":{"x":"#y"},"any":[1,"2"],"self":{"name":"zz","count":2},"slash":{"a/b":"s","c~d":"s"}}`, nil},
		{"integer written with a zero fraction", `{"name":"ab","count":2.0}`, nil},
		{"null where null is one of the types", `{"name":"ab","count":1,"ratio":null}`, nil},
		{"enum member that is a number", `{"name":"ab","count":1,"kind":1}`, nil},

		{"root not an object", `[]`, []string{
			"(root): is an array, want object",
		}},
		{"missing required properties", `{}`, []string{
			`(root): missing required property "name"`,
			`(root): missing required property "count"`,
		}},
		{"additional property", `{"name":"ab","count":1,"extra":1}`, []string{
			`/extra: property "extra" is not allowed`,
		}},
		{"string too short and not matching", `{"name":"A","count":1}`, []string{
			"/name: is 1 characters, want at least 2",
			`/name: "A" does not match pattern "^[a-z]+$"`,
		}},
		{"string length counts characters, not bytes", `{"name":"ééééé","count":1}`, []string{
			"/name: is 5 characters, want at most 4",
			`/name: "ééééé" does not match pattern`,
		}},
		{"fractional integer", `{"name":"ab","count":1.5}`, []string{
			"/count: is a number, want integer",
		}},
		{"integer below minimum", `{"name":"ab","count":0}`, []string{
			"/count: 0 is less than the minimum 1",
		}},
		{"integer above maximum", `{"name":"ab","count":11}`, []string{
			"/count: 11 is greater than the maximum 10",
		}},
		{"large integer compared exactly", `{"name":"ab","count":100000000000000000001}`, []string{
			"/count: 100000000000000000001 is greater than the maximum 10",
		}},
		{"number below a fractional minimum", `{"name":"ab","count":1,"ratio":0.25}`, []string{
			"/ratio: 0.25 is less than the minimum 1/2",
		}},
		{"wrong type for a multi-type property", `{"name":"ab","count":1,"ratio":"x"}`, []string{
			"/ratio: is a string, want number or null",
		}},
		{"string where integer wanted", `{"name":"ab","count":"1"}`, []string{
			"/count: is a string, want integer",
		}},
		{"boolean type", `{"name":"ab","count":1,"flag":0}`, []string{
			"/flag: is an integer, want boolean",
		}},
		{"enum miss", `{"name":"ab","count":1,"kind":"b"}`, []string{
			`/kind: "b" is not one of ["a",1,null,{"k":[1]}]`,
		}},
		{"enum object with different member", `{"name":"ab","count":1,"kind":{"k":[2]}}`, []string{
			`/kind: {"k":[2]} is not one of`,
		}},
		{"array too short", `{"name":"ab","count":1,"tags":[]}`, []string{
			"/tags: has 0 items, want at least 1",
		}},
		{"array too long", `{"name":"ab","count":1,"tags":["#a","#b","#c","#d"]}`, []string{
			"/tags: has 4 items, want at most 3",
		}},
		{"duplicate items", `{"name":"ab","count":1,"tags":["#a","#b","#a"]}`, []string{
			`/tags: items 0 and 2 are both "#a"`,
		}},
		{"items via $ref into $defs", `{"name":"ab","count":1,"tags":["#a","b"]}`, []string{
			`/tags/1: "b" does not match pattern "^#"`,
		}},
		{"additionalProperties as a schema", `{"name":"ab","count":1,"meta":{"x":"#ok","y":3}}`, []string{
			// pattern applies only to strings, so the type error is the
			// only one.
			"/meta/y: is an integer, want string",
		}},
		{"false schema", `{"name":"ab","count":1,"never":1}`, []string{
			"/never: no value is allowed here",
		}},
		{"recursive $ref to the root", `{"name":"ab","count":1,"self":{"name":"ab"}}`, []string{
			`/self: missing required property "count"`,
		}},
		{"property names escaped in the path", `{"name":"ab","count":1,"slash":{"a/b":1,"c~d":2}}`, []string{
			"/slash/a~1b: is an integer, want string",
			"/slash/c~0d: is an integer, want string",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs, err := s.ValidateJSON([]byte(tt.doc))
			if err != nil {
				t.Fatalf("ValidateJSON: %v", err)
			}
			got := make([]string, len(errs))
			for i, e := range errs {
				got[i] = e.Error()
			}
			if len(got) != len(tt.want) {
				t.Fatalf("errors = %q, want %d matching %q", got, len(tt.want), tt.want)
			}
			for i := range got {
				if !strings.HasPrefix(got[i], strings.SplitN(tt.want[i], ": ", 2)[0]+": ") || !strings.Contains(got[i], strings.SplitN(tt.want[i], ": ", 2)[1]) {
					t.Errorf("error %d = %q, want %q", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestValidationError_KeywordPath(t *testing.T) {
	s, err := Compile([]byte(testSchema))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	tests := []struct {
		name, doc, wantInstance, wantKeyword string
	}{
		{"keyword path follows $ref", `{"name":"ab","count":1,"tags":["x"]}`, "/tags/0", "/$defs/tag/pattern"},
		{"additional property points at additionalProperties", `{"name":"ab","count":1,"z":1}`, "/z", "/additionalProperties"},
		{"required at the root", `{"name":"ab"}`, "", "/required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs, err := s.ValidateJSON([]byte(tt.doc))
			if err != nil {
				t.Fatalf("ValidateJSON: %v", err)
			}
			if len(errs) != 1 {
				t.Fatalf("errors = %v, want exactly one", errs)
			}
			if errs[0].InstancePath != tt.wantInstance || errs[0].KeywordPath != tt.wantKeyword {
				t.Errorf("error at %q via %q, want %q via %q", errs[0].InstancePath, errs[0].KeywordPath, tt.wantInstance, tt.wantKeyword)
			}
		})
	}
}

func TestValidateJSON_RejectsMalformedDocuments(t *testing.T) {
	s, err := Compile([]byte(`true`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	for _, doc := range []string{``, `{`, `1 2`} {
		t.Run(doc, func(t *testing.T) {
			if _, err := s.ValidateJSON([]byte(doc)); err == nil {
				t.Errorf("ValidateJSON(%q) returned no error", doc)
			}
		})
	}
}

func TestSupportedKeywords(t *testing.T) {
	got := SupportedKeywords()
	if !slices.IsSorted(got) {
		t.Errorf("SupportedKeywords() = %v, want sorted", got)
	}
	for _, k := range []string{"$ref", "$defs", "additionalProperties", "items", "pattern", "uniqueItems", "enum", "minimum"} {
		if !slices.Contains(got, k) {
			t.Errorf("SupportedKeywords() is missing %q", k)
		}
	}
	// Each one must really be accepted by Compile.
	for _, k := range got {
		if _, err := Compile([]byte(`{"` + k + `":` + sampleValue(k) + `}`)); err != nil {
			t.Errorf("Compile rejects supported keyword %q: %v", k, err)
		}
	}
}

func sampleValue(keyword string) string {
	switch keyword {
	case "$schema":
		return `"` + Draft + `"`
	case "$ref":
		return `"#"`
	case "$defs", "properties":
		return `{}`
	case "additionalProperties", "items":
		return `true`
	case "required", "enum":
		return `[]`
	case "uniqueItems":
		return `false`
	case "type":
		return `"string"`
	case "minItems", "maxItems", "minLength", "maxLength", "minimum", "maximum":
		return `1`
	default:
		return `"x"`
	}
}

// TestValidate_MessagesShowAngleBrackets guards against encoding/json's
// default HTML escaping, which would print Option<u32> as
// Option\u003cu32\u003e in exactly the messages about type names.
func TestValidate_MessagesShowAngleBrackets(t *testing.T) {
	s, err := Compile([]byte(`{"pattern":"^[a-z]+$","enum":["Vec<u32>"]}`))
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	errs := s.Validate("Option<u32>")
	if len(errs) != 2 {
		t.Fatalf("errors = %v, want two", errs)
	}
	for _, e := range errs {
		if strings.Contains(e.Error(), `\u003c`) || !strings.Contains(e.Error(), "Option<u32>") {
			t.Errorf("error = %q, want the value printed as Option<u32>", e)
		}
	}
}
