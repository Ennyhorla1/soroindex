package apiref

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseYAML(t *testing.T) {
	tests := []struct {
		name, yaml, want string
	}{
		{"mapping with typed scalars", "a: 1\nb: true\nc: null\nd: ~\ne: x y\nf: -2.5\ng: false\n", `{"a":1,"b":true,"c":null,"d":null,"e":"x y","f":-2.5,"g":false}`},
		{"keys keep document order", "z: 1\na: 2\nm: 3\n", `{"z":1,"a":2,"m":3}`},
		{"quoted scalars stay strings", "a: \"1\"\nb: 'true'\nc: \"x \\\"q\\\" #no\"\nd: 'it''s'\n", `{"a":"1","b":"true","c":"x \"q\" #no","d":"it's"}`},
		{"quoted key", "\"200\":\n  x: 1\n", `{"200":{"x":1}}`},
		{"comments and blank lines", "# top\na: 1 # trailing\n\n  # indented comment\nb: \"#/not/a/comment\"\n", `{"a":1,"b":"#/not/a/comment"}`},
		{"nested mappings", "a:\n  b:\n    c: d\n  e: f\ng: h\n", `{"a":{"b":{"c":"d"},"e":"f"},"g":"h"}`},
		{"sequence of scalars", "a:\n  - x\n  - 2\n", `{"a":["x",2]}`},
		{"sequence at its key's indentation", "a:\n- x\n- y\nb: 1\n", `{"a":["x","y"],"b":1}`},
		{"sequence of mappings", "p:\n  - name: id\n    in: path\n  - $ref: \"#/c\"\n", `{"p":[{"in":"path","name":"id"},{"$ref":"#/c"}]}`},
		{"sequence item holding a nested block", "a:\n  -\n    b: 1\n  -\n", `{"a":[{"b":1},null]}`},
		{"flow sequences", "a: [x, \"y, z\", 3]\nb: []\nc: [\"string\", \"null\"]\n", `{"a":["x","y, z",3],"b":[],"c":["string","null"]}`},
		{"literal block keeps one newline", "d: |\n  line one\n    indented\n\n  line three\ne: 1\n", `{"d":"line one\n  indented\n\nline three\n","e":1}`},
		{"literal block strip", "d: |-\n  x\n  y\n", `{"d":"x\ny"}`},
		{"empty value", "a:\nb: 1\n", `{"a":null,"b":1}`},
		{"CRLF line endings", "a: 1\r\nb: 2\r\n", `{"a":1,"b":2}`},
		{"unicode", "d: Full C… strkey\n", `{"d":"Full C… strkey"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, err := parseYAML([]byte(tt.yaml))
			if err != nil {
				t.Fatalf("parseYAML: %v", err)
			}
			got, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			// Compare as decoded JSON so key order inside the want string
			// does not matter, except where the test is about order.
			if tt.name == "keys keep document order" {
				if string(got) != tt.want {
					t.Errorf("got %s, want %s", got, tt.want)
				}
				return
			}
			var g, w any
			if err := json.Unmarshal(got, &g); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tt.want), &w); err != nil {
				t.Fatal(err)
			}
			gj, _ := json.Marshal(g)
			wj, _ := json.Marshal(w)
			if string(gj) != string(wj) {
				t.Errorf("got %s, want %s", gj, wj)
			}
		})
	}
}

// TestParseYAML_RejectsUnsupported checks that YAML outside the subset is
// an error naming its line, never a silent misreading.
func TestParseYAML_RejectsUnsupported(t *testing.T) {
	tests := []struct {
		name, yaml, wantIn string
	}{
		{"empty document", "# only a comment\n", "empty document"},
		{"tab indentation", "a:\n\tb: 1\n", "line 2: tab indentation"},
		{"document marker", "---\na: 1\n", "line 1: document markers"},
		{"anchor", "a: &x 1\n", "line 1: unsupported YAML construct"},
		{"alias", "a: *x\n", "line 1: unsupported YAML construct"},
		{"tag", "a: !!str 1\n", "line 1: unsupported YAML construct"},
		{"flow mapping", "a: {b: 1}\n", "line 1: flow mappings are not supported"},
		{"folded block scalar", "a: >\n  x\n", "line 1: block scalar \">\" is not supported"},
		{"keep-chomping literal", "a: |+\n  x\n", "line 1: block scalar \"|+\" is not supported"},
		{"multi-line plain scalar", "a: one\n  two\n", "line 2: unexpected indentation"},
		{"duplicate key", "a: 1\na: 2\n", "line 2: duplicate key \"a\""},
		{"plain scalar with colon-space", "a: b: c\n", "line 1: plain scalar \"b: c\" contains ': '"},
		{"line that is not key: value", "just text\n", "line 1: expected 'key: value'"},
		{"unterminated quoted key", "\"a: 1\n", "line 1: unterminated quoted key"},
		{"quoted key without colon", "\"a\" 1\n", "line 1: expected ':' after quoted key"},
		{"bad escape in quoted key", "\"\\q\": 1\n", "line 1: quoted key"},
		{"malformed double quote", "a: \"x\" y\n", "line 1: malformed double-quoted scalar"},
		{"bad escape in double quote", "a: \"\\q\"\n", "line 1: double-quoted scalar"},
		{"malformed single quote", "a: 'x\n", "line 1: malformed single-quoted scalar"},
		{"stray single quote", "a: 'x'y'\n", "line 1: malformed single-quoted scalar"},
		{"unclosed flow sequence", "a: [x,\n  y]\n", "line 1: flow sequences must close on the same line"},
		{"unsupported key", "&a: 1\n", "line 1: unsupported key"},
		{"sequence where a key belongs", "a: 1\n- b\n", "line 2: sequence item where a mapping key was expected"},
		{"over-indented first line", "a:\n    b: 1\n   c: 2\n", "line 3: unexpected indentation"},
		{"over-indented sequence item", "a:\n  - x\n     - y\n", "line 3: unexpected indentation 5 inside a sequence"},
		{"content after the document", "  a: 1\nb: 2\n", "line 2: unexpected content"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, err := parseYAML([]byte(tt.yaml))
			if err == nil {
				got, _ := json.Marshal(v)
				t.Fatalf("parseYAML(%q) = %s, want an error containing %q", tt.yaml, got, tt.wantIn)
			}
			if !strings.Contains(err.Error(), tt.wantIn) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantIn)
			}
		})
	}
}
