// Package jsonschema validates JSON documents against the subset of JSON
// Schema draft 2020-12 that rules/schema.json uses. It exists so that
// go test checks every rule file against the schema without Python: a
// rule-file pull request that breaks the schema fails the test job, not
// only the lint job's check-jsonschema step, which stays as a second,
// independent implementation.
//
// The subset is deliberately closed. Compile rejects any keyword it does
// not implement, naming the keyword and where it appears, so a schema
// change that starts relying on one fails loudly instead of being
// silently ignored and passing every document.
package jsonschema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Draft is the only $schema value Compile accepts. Earlier drafts give
// items and $ref different meanings, so a schema declaring one is
// rejected rather than validated with the wrong rules.
const Draft = "https://json-schema.org/draft/2020-12/schema"

// errUnsupported means a schema uses a keyword, or a form of a keyword,
// that this package does not implement.
var errUnsupported = errors.New("unsupported JSON Schema feature")

// errInvalidSchema means a schema is not valid JSON Schema: a keyword has
// a value of the wrong type, or a $ref points nowhere.
var errInvalidSchema = errors.New("invalid JSON Schema")

// keywords lists every keyword Compile accepts. Annotations are accepted
// and ignored, as the specification allows.
var keywords = map[string]bool{
	// Core and annotations.
	"$schema": true, "$id": true, "$comment": true, "$defs": true, "$ref": true,
	"title": true, "description": true,
	// Any instance.
	"type": true, "enum": true,
	// Objects.
	"properties": true, "required": true, "additionalProperties": true,
	// Arrays.
	"items": true, "minItems": true, "maxItems": true, "uniqueItems": true,
	// Strings.
	"pattern": true, "minLength": true, "maxLength": true,
	// Numbers.
	"minimum": true, "maximum": true,
}

// SupportedKeywords returns the keywords Compile accepts, sorted.
func SupportedKeywords() []string {
	out := make([]string, 0, len(keywords))
	for k := range keywords {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var jsonTypes = map[string]bool{
	"object": true, "array": true, "string": true, "integer": true,
	"number": true, "boolean": true, "null": true,
}

// Schema is a compiled schema, safe for concurrent use.
type Schema struct {
	root *node
}

// node is one compiled (sub)schema.
type node struct {
	loc string // JSON Pointer of this schema within the root schema

	// always is set for a boolean schema: true accepts anything, false
	// accepts nothing.
	always *bool

	ref *node

	types []string
	enum  []any

	properties           map[string]*node
	required             []string
	additionalProperties *node

	items                *node
	minItems, maxItems   *int
	uniqueItems          bool
	pattern              *regexp.Regexp
	minLength, maxLength *int
	minimum, maximum     *big.Rat
}

// ValidationError is one way a document fails a schema.
type ValidationError struct {
	// InstancePath is the JSON Pointer (RFC 6901) of the failing value in
	// the document; "" is the document itself.
	InstancePath string
	// KeywordPath is the JSON Pointer of the failing keyword in the
	// schema, after following any $ref.
	KeywordPath string
	// Message says what is wrong, in terms of the value.
	Message string
}

func (e *ValidationError) Error() string {
	at := e.InstancePath
	if at == "" {
		at = "(root)"
	}
	return fmt.Sprintf("%s: %s", at, e.Message)
}

// Compile parses a schema. Every keyword it uses must be one this package
// implements (SupportedKeywords), every $ref must be a local JSON Pointer,
// and every keyword value must have the type the specification requires.
// Subschemas under $defs are checked even if nothing refers to them.
func Compile(schemaJSON []byte) (*Schema, error) {
	raw, err := decode(schemaJSON)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errInvalidSchema, err)
	}
	c := &compiler{root: raw, byLoc: map[string]*node{}}
	root, err := c.compile(raw, "")
	if err != nil {
		return nil, err
	}
	return &Schema{root: root}, nil
}

// ValidateJSON decodes doc and validates it. The error is non-nil only when
// doc is not a single JSON value; schema violations come back as the
// slice, ordered by where they occur in the document.
func (s *Schema) ValidateJSON(doc []byte) ([]*ValidationError, error) {
	v, err := decode(doc)
	if err != nil {
		return nil, err
	}
	return s.Validate(v), nil
}

// Validate checks a value decoded with json.Decoder.UseNumber, which
// keeps numbers exact so that "integer" and the numeric bounds are judged
// on the number written rather than on a float64 approximation of it.
func (s *Schema) Validate(v any) []*ValidationError {
	var errs []*ValidationError
	s.root.validate(v, "", &errs)
	sort.SliceStable(errs, func(i, j int) bool { return errs[i].InstancePath < errs[j].InstancePath })
	return errs
}

func decode(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("decode JSON: %w", err)
	}
	if dec.More() {
		return nil, errors.New("decode JSON: trailing data after the first value")
	}
	return v, nil
}

type compiler struct {
	root  any
	byLoc map[string]*node
}

func (c *compiler) compile(raw any, loc string) (*node, error) {
	if n, ok := c.byLoc[loc]; ok {
		return n, nil
	}
	n := &node{loc: loc}
	// Registered before the children are compiled, so a $ref cycle
	// resolves to this node instead of recursing forever.
	c.byLoc[loc] = n

	if b, ok := raw.(bool); ok {
		n.always = &b
		return n, nil
	}
	obj, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: schema at %q is %s, want an object or a boolean", errInvalidSchema, display(loc), kindOf(raw))
	}

	names := make([]string, 0, len(obj))
	for k := range obj {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if !keywords[k] {
			return nil, fmt.Errorf("%w: keyword %q at %q", errUnsupported, k, display(child(loc, k)))
		}
	}

	for _, k := range names {
		if err := c.keyword(n, k, obj[k], child(loc, k)); err != nil {
			return nil, err
		}
	}
	return n, nil
}

func (c *compiler) keyword(n *node, k string, v any, loc string) error {
	switch k {
	case "$schema":
		if s, ok := v.(string); !ok || s != Draft {
			return fmt.Errorf("%w: $schema at %q is %v, want %q", errUnsupported, display(loc), v, Draft)
		}
	case "$id":
		// A nested $id changes the base URI that $ref resolves against,
		// which this package does not track.
		if n.loc != "" {
			return fmt.Errorf("%w: $id at %q: only the root schema may set $id", errUnsupported, display(loc))
		}
		if _, ok := v.(string); !ok {
			return typeErr(loc, v, "a string")
		}
	case "$comment", "title", "description":
		if _, ok := v.(string); !ok {
			return typeErr(loc, v, "a string")
		}
	case "$defs":
		defs, ok := v.(map[string]any)
		if !ok {
			return typeErr(loc, v, "an object")
		}
		for _, name := range sortedKeys(defs) {
			if _, err := c.compile(defs[name], child(loc, name)); err != nil {
				return err
			}
		}
	case "$ref":
		s, ok := v.(string)
		if !ok {
			return typeErr(loc, v, "a string")
		}
		target, raw, err := c.resolve(s)
		if err != nil {
			return fmt.Errorf("$ref at %q: %w", display(loc), err)
		}
		ref, err := c.compile(raw, target)
		if err != nil {
			return err
		}
		n.ref = ref
	case "type":
		switch t := v.(type) {
		case string:
			n.types = []string{t}
		case []any:
			for _, e := range t {
				s, ok := e.(string)
				if !ok {
					return typeErr(loc, v, "a string or an array of strings")
				}
				n.types = append(n.types, s)
			}
		default:
			return typeErr(loc, v, "a string or an array of strings")
		}
		for _, t := range n.types {
			if !jsonTypes[t] {
				return fmt.Errorf("%w: type at %q names unknown type %q", errInvalidSchema, display(loc), t)
			}
		}
	case "enum":
		vals, ok := v.([]any)
		if !ok {
			return typeErr(loc, v, "an array")
		}
		n.enum = vals
	case "properties":
		props, ok := v.(map[string]any)
		if !ok {
			return typeErr(loc, v, "an object")
		}
		n.properties = make(map[string]*node, len(props))
		for _, name := range sortedKeys(props) {
			p, err := c.compile(props[name], child(loc, name))
			if err != nil {
				return err
			}
			n.properties[name] = p
		}
	case "required":
		vals, ok := v.([]any)
		if !ok {
			return typeErr(loc, v, "an array of strings")
		}
		for _, e := range vals {
			s, ok := e.(string)
			if !ok {
				return typeErr(loc, v, "an array of strings")
			}
			n.required = append(n.required, s)
		}
	case "additionalProperties":
		p, err := c.compile(v, loc)
		if err != nil {
			return err
		}
		n.additionalProperties = p
	case "items":
		// Draft 2019-09 and earlier allowed an array here (tuple form);
		// 2020-12 moved that to prefixItems, which is not supported.
		if _, isArray := v.([]any); isArray {
			return fmt.Errorf("%w: items at %q is an array (the pre-2020-12 tuple form)", errUnsupported, display(loc))
		}
		p, err := c.compile(v, loc)
		if err != nil {
			return err
		}
		n.items = p
	case "minItems", "maxItems", "minLength", "maxLength":
		i, err := nonNegativeInt(v, loc)
		if err != nil {
			return err
		}
		switch k {
		case "minItems":
			n.minItems = &i
		case "maxItems":
			n.maxItems = &i
		case "minLength":
			n.minLength = &i
		default:
			n.maxLength = &i
		}
	case "uniqueItems":
		b, ok := v.(bool)
		if !ok {
			return typeErr(loc, v, "a boolean")
		}
		n.uniqueItems = b
	case "pattern":
		s, ok := v.(string)
		if !ok {
			return typeErr(loc, v, "a string")
		}
		// JSON Schema patterns are ECMA-262; Go's RE2 accepts the subset
		// without backreferences and lookaround. A pattern RE2 cannot
		// compile is reported here rather than skipped.
		re, err := regexp.Compile(s)
		if err != nil {
			return fmt.Errorf("%w: pattern at %q: %w", errUnsupported, display(loc), err)
		}
		n.pattern = re
	case "minimum", "maximum":
		r, ok := number(v)
		if !ok {
			return typeErr(loc, v, "a number")
		}
		if k == "minimum" {
			n.minimum = r
		} else {
			n.maximum = r
		}
	}
	return nil
}

// resolve finds the schema a local $ref names. Only same-document JSON
// Pointer fragments are supported, which is all a self-contained schema
// needs.
func (c *compiler) resolve(ref string) (string, any, error) {
	if ref != "#" && !strings.HasPrefix(ref, "#/") {
		return "", nil, fmt.Errorf("%w: %q is not a local JSON Pointer reference", errUnsupported, ref)
	}
	pointer := strings.TrimPrefix(ref, "#")
	cur := c.root
	if pointer == "" {
		return "", cur, nil
	}
	for _, tok := range strings.Split(pointer[1:], "/") {
		tok = strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~")
		switch v := cur.(type) {
		case map[string]any:
			next, ok := v[tok]
			if !ok {
				return "", nil, fmt.Errorf("%w: %q points nowhere", errInvalidSchema, ref)
			}
			cur = next
		case []any:
			i, err := strconv.Atoi(tok)
			if err != nil || i < 0 || i >= len(v) {
				return "", nil, fmt.Errorf("%w: %q points nowhere", errInvalidSchema, ref)
			}
			cur = v[i]
		default:
			return "", nil, fmt.Errorf("%w: %q points nowhere", errInvalidSchema, ref)
		}
	}
	return pointer, cur, nil
}

func (n *node) validate(v any, path string, errs *[]*ValidationError) {
	fail := func(keyword, format string, args ...any) {
		*errs = append(*errs, &ValidationError{
			InstancePath: path,
			KeywordPath:  child(n.loc, keyword),
			Message:      fmt.Sprintf(format, args...),
		})
	}

	if n.always != nil {
		if !*n.always {
			*errs = append(*errs, &ValidationError{InstancePath: path, KeywordPath: n.loc, Message: "no value is allowed here"})
		}
		return
	}
	if n.ref != nil {
		n.ref.validate(v, path, errs)
	}

	if len(n.types) > 0 && !hasType(v, n.types) {
		fail("type", "is %s, want %s", kindOf(v), strings.Join(n.types, " or "))
	}
	if n.enum != nil && !inEnum(v, n.enum) {
		fail("enum", "%s is not one of %s", render(v), render(n.enum))
	}

	switch x := v.(type) {
	case map[string]any:
		n.validateObject(x, path, fail, errs)
	case []any:
		n.validateArray(x, path, fail, errs)
	case string:
		count := utf8.RuneCountInString(x)
		if n.minLength != nil && count < *n.minLength {
			fail("minLength", "is %d characters, want at least %d", count, *n.minLength)
		}
		if n.maxLength != nil && count > *n.maxLength {
			fail("maxLength", "is %d characters, want at most %d", count, *n.maxLength)
		}
		if n.pattern != nil && !n.pattern.MatchString(x) {
			fail("pattern", "%s does not match pattern %q", render(x), n.pattern.String())
		}
	case json.Number:
		r, ok := number(x)
		if !ok {
			break
		}
		if n.minimum != nil && r.Cmp(n.minimum) < 0 {
			fail("minimum", "%s is less than the minimum %s", x, n.minimum.RatString())
		}
		if n.maximum != nil && r.Cmp(n.maximum) > 0 {
			fail("maximum", "%s is greater than the maximum %s", x, n.maximum.RatString())
		}
	}
}

func (n *node) validateObject(obj map[string]any, path string, fail func(string, string, ...any), errs *[]*ValidationError) {
	for _, name := range n.required {
		if _, ok := obj[name]; !ok {
			fail("required", "missing required property %q", name)
		}
	}
	for _, name := range sortedKeys(obj) {
		at := child(path, name)
		if p, ok := n.properties[name]; ok {
			p.validate(obj[name], at, errs)
			continue
		}
		if n.additionalProperties == nil {
			continue
		}
		if a := n.additionalProperties; a.always != nil && !*a.always {
			*errs = append(*errs, &ValidationError{
				InstancePath: at,
				KeywordPath:  a.loc,
				Message:      fmt.Sprintf("property %q is not allowed", name),
			})
			continue
		}
		n.additionalProperties.validate(obj[name], at, errs)
	}
}

func (n *node) validateArray(arr []any, path string, fail func(string, string, ...any), errs *[]*ValidationError) {
	if n.minItems != nil && len(arr) < *n.minItems {
		fail("minItems", "has %d items, want at least %d", len(arr), *n.minItems)
	}
	if n.maxItems != nil && len(arr) > *n.maxItems {
		fail("maxItems", "has %d items, want at most %d", len(arr), *n.maxItems)
	}
	if n.uniqueItems {
		for i := range arr {
			for j := i + 1; j < len(arr); j++ {
				if equal(arr[i], arr[j]) {
					fail("uniqueItems", "items %d and %d are both %s", i, j, render(arr[i]))
				}
			}
		}
	}
	if n.items != nil {
		for i, item := range arr {
			n.items.validate(item, child(path, strconv.Itoa(i)), errs)
		}
	}
}

func hasType(v any, types []string) bool {
	for _, t := range types {
		switch t {
		case "object":
			if _, ok := v.(map[string]any); ok {
				return true
			}
		case "array":
			if _, ok := v.([]any); ok {
				return true
			}
		case "string":
			if _, ok := v.(string); ok {
				return true
			}
		case "boolean":
			if _, ok := v.(bool); ok {
				return true
			}
		case "null":
			if v == nil {
				return true
			}
		case "number":
			if _, ok := v.(json.Number); ok {
				return true
			}
		case "integer":
			// 2020-12: any number with a zero fractional part, so 1.0 is
			// an integer.
			if r, ok := number(v); ok && r.IsInt() {
				return true
			}
		}
	}
	return false
}

func inEnum(v any, enum []any) bool {
	for _, e := range enum {
		if equal(v, e) {
			return true
		}
	}
	return false
}

// equal is JSON equality: numbers compare by value (1 equals 1.0), objects
// by their members regardless of order.
func equal(a, b any) bool {
	switch x := a.(type) {
	case json.Number:
		ra, ok := number(x)
		rb, ok2 := number(b)
		return ok && ok2 && ra.Cmp(rb) == 0
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, xv := range x {
			yv, ok := y[k]
			if !ok || !equal(xv, yv) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !equal(x[i], y[i]) {
				return false
			}
		}
		return true
	default:
		// string, bool, nil
		return a == b
	}
}

// number converts a decoded JSON number to an exact rational.
func number(v any) (*big.Rat, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(string(n))
	return r, ok
}

func nonNegativeInt(v any, loc string) (int, error) {
	r, ok := number(v)
	if !ok || !r.IsInt() || r.Sign() < 0 || !r.Num().IsInt64() {
		return 0, typeErr(loc, v, "a non-negative integer")
	}
	i := r.Num().Int64()
	if int64(int(i)) != i {
		return 0, typeErr(loc, v, "a non-negative integer")
	}
	return int(i), nil
}

func typeErr(loc string, v any, want string) error {
	return fmt.Errorf("%w: %q is %s, want %s", errInvalidSchema, display(loc), kindOf(v), want)
}

func kindOf(v any) string {
	switch x := v.(type) {
	case map[string]any:
		return "an object"
	case []any:
		return "an array"
	case string:
		return "a string"
	case bool:
		return "a boolean"
	case nil:
		return "null"
	case json.Number:
		if r, ok := number(x); ok && r.IsInt() {
			return "an integer"
		}
		return "a number"
	default:
		return fmt.Sprintf("%T", v)
	}
}

// render formats a value as compact JSON for a message. HTML escaping is
// off because rule-file type names are full of < and > (Option<u32>), and
// \u003c in an error message hides the very characters being reported.
func render(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Sprintf("%v", v)
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// child appends one reference token to a JSON Pointer, escaping it per
// RFC 6901.
func child(pointer, token string) string {
	return pointer + "/" + strings.ReplaceAll(strings.ReplaceAll(token, "~", "~0"), "/", "~1")
}

func display(pointer string) string {
	if pointer == "" {
		return "(root)"
	}
	return pointer
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
