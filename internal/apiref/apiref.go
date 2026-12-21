// Package apiref generates the reference section of docs/api.md (paths,
// parameters, responses, response fields and error codes) from
// docs/openapi.yaml, so the two descriptions of the API cannot drift. The
// hand-written introduction, the captured requests and the fixture
// snapshots around it are left untouched: only the text between Begin and
// End is replaced.
//
// make api-reference rewrites the section, and TestReferenceIsCurrent
// fails CI when the committed page does not match the spec.
package apiref

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Begin and End delimit the generated section of docs/api.md.
const (
	Begin = "<!-- BEGIN API reference: generated from docs/openapi.yaml by `make api-reference`; do not edit by hand -->"
	End   = "<!-- END API reference -->"
)

// httpMethods is the order operations are listed in under one path.
var httpMethods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

// Update returns page with its generated section replaced by the reference
// rendered from spec.
func Update(page string, spec []byte) (string, error) {
	ref, err := Render(spec)
	if err != nil {
		return "", err
	}
	return splice(page, ref)
}

func splice(page, generated string) (string, error) {
	b := strings.Index(page, Begin)
	e := strings.Index(page, End)
	if b < 0 || e < 0 {
		return "", errors.New("docs/api.md lacks the generated reference markers")
	}
	if strings.Count(page, Begin) != 1 || strings.Count(page, End) != 1 || e < b {
		return "", errors.New("docs/api.md must contain the reference markers once each, begin before end")
	}
	return page[:b+len(Begin)] + "\n" + generated + page[e:], nil
}

// Render returns the generated reference, without the markers.
func Render(specYAML []byte) (string, error) {
	v, err := parseYAML(specYAML)
	if err != nil {
		return "", fmt.Errorf("docs/openapi.yaml: %w", err)
	}
	spec, ok := v.(*yamlMap)
	if !ok {
		return "", errors.New("docs/openapi.yaml: top level is not a mapping")
	}
	r := &renderer{spec: spec}
	r.render()
	if len(r.errs) > 0 {
		return "", fmt.Errorf("docs/openapi.yaml: %w", errors.Join(r.errs...))
	}
	return r.out.String(), nil
}

type renderer struct {
	spec *yamlMap
	out  strings.Builder
	errs []error
}

type operation struct {
	method, path string
	op           *yamlMap
}

func (r *renderer) printf(format string, args ...any) { fmt.Fprintf(&r.out, format, args...) }

func (r *renderer) fail(format string, args ...any) {
	r.errs = append(r.errs, fmt.Errorf(format, args...))
}

func (r *renderer) render() {
	paths := asMap(r.spec.get("paths"))
	if paths == nil || len(paths.keys) == 0 {
		r.fail("no paths")
		return
	}
	var ops []operation
	for _, p := range paths.keys {
		item := asMap(paths.get(p))
		for _, m := range httpMethods {
			if op := asMap(item.get(m)); op != nil {
				ops = append(ops, operation{method: strings.ToUpper(m), path: p, op: op})
			}
		}
	}

	r.printf("## Reference\n\n")
	r.printf("This section is generated from [openapi.yaml](openapi.yaml) (OpenAPI %s). Edit the spec, then run `make api-reference`; CI fails when this section and the spec disagree.\n\n", str(r.spec.get("openapi")))

	r.printf("| Endpoint | Summary |\n| --- | --- |\n")
	for _, o := range ops {
		r.printf("| `%s %s` | %s |\n", o.method, o.path, cell(str(o.op.get("summary"))))
	}
	r.printf("\n")

	for _, o := range ops {
		r.operation(o)
	}
	r.schemas()
	r.errorCodes(ops)
}

func (r *renderer) operation(o operation) {
	r.printf("### `%s %s`\n\n", o.method, o.path)
	if s := str(o.op.get("summary")); s != "" {
		r.printf("%s.\n\n", strings.TrimSuffix(s, "."))
	}
	if d := strings.TrimSpace(str(o.op.get("description"))); d != "" {
		r.printf("%s\n\n", d)
	}

	params := asList(o.op.get("parameters"))
	if len(params) > 0 {
		r.printf("| Parameter | In | Type | Required | Description |\n| --- | --- | --- | --- | --- |\n")
		for _, raw := range params {
			p := r.resolve(raw)
			if p == nil {
				continue
			}
			req := "no"
			if b, _ := p.get("required").(bool); b {
				req = "yes"
			}
			schema := r.resolve(p.get("schema"))
			r.printf("| `%s` | %s | %s | %s | %s |\n", str(p.get("name")), str(p.get("in")), cell(r.typeOf(schema, true)), req, cell(str(p.get("description"))))
		}
		r.printf("\n")
	}

	responses := asMap(o.op.get("responses"))
	if responses == nil || len(responses.keys) == 0 {
		r.fail("%s %s: no responses", o.method, o.path)
		return
	}
	r.printf("| Status | Meaning | Body |\n| --- | --- | --- |\n")
	for _, status := range responses.keys {
		resp := r.resolve(responses.get(status))
		if resp == nil {
			continue
		}
		r.printf("| %s | %s | %s |\n", status, cell(str(resp.get("description"))), cell(r.body(resp)))
	}
	r.printf("\n")
}

// body describes a response's content: its schema and, when it is not
// JSON, the media type.
func (r *renderer) body(resp *yamlMap) string {
	content := asMap(resp.get("content"))
	if content == nil {
		return "none"
	}
	var parts []string
	for _, media := range content.keys {
		mt := asMap(content.get(media))
		t := r.typeOf(asMap(mt.get("schema")), false)
		if media == "text/event-stream" {
			t += " events (`text/event-stream`)"
		} else if media != "application/json" {
			t += fmt.Sprintf(" (`%s`)", media)
		}
		parts = append(parts, t)
	}
	if h := asMap(resp.get("headers")); h != nil {
		for _, name := range h.keys {
			parts = append(parts, fmt.Sprintf("header `%s`", name))
		}
	}
	return strings.Join(parts, "; ")
}

func (r *renderer) schemas() {
	schemas := asMap(asMap(r.spec.get("components")).get("schemas"))
	if schemas == nil {
		r.fail("no components.schemas")
		return
	}
	r.printf("### Response schemas\n\n")
	r.printf("Fields marked required are always present; an optional field may be absent. A type ending in \"or null\" is present with a null value when there is nothing to report.\n\n")
	for _, name := range schemas.keys {
		s := asMap(schemas.get(name))
		r.printf("#### `%s`\n\n", name)
		if d := strings.TrimSpace(str(s.get("description"))); d != "" {
			r.printf("%s\n\n", d)
		}
		props, required := r.fields(s)
		if props == nil || len(props.keys) == 0 {
			r.printf("Type: %s.\n\n", r.typeOf(s, false))
			continue
		}
		if t := r.typeOf(s, false); t != "object" {
			r.printf("Type: %s.\n\n", t)
		}
		r.printf("| Field | Type | Required | Description |\n| --- | --- | --- | --- |\n")
		for _, f := range props.keys {
			fs := asMap(props.get(f))
			req := "no"
			if slices.Contains(required, f) {
				req = "yes"
			}
			desc := str(fs.get("description"))
			if desc == "" {
				desc = str(r.resolve(fs).get("description"))
			}
			r.printf("| `%s` | %s | %s | %s |\n", f, cell(r.typeOf(fs, true)), req, cell(desc))
		}
		r.printf("\n")
	}
}

// fields returns an object schema's properties and required list, merging
// the members of an allOf.
func (r *renderer) fields(s *yamlMap) (*yamlMap, []string) {
	parts := []*yamlMap{s}
	if all := asList(s.get("allOf")); all != nil {
		parts = nil
		for _, p := range all {
			parts = append(parts, r.resolve(p))
		}
	}
	merged := &yamlMap{vals: map[string]any{}}
	var required []string
	for _, p := range parts {
		props := asMap(p.get("properties"))
		if props != nil {
			for _, k := range props.keys {
				if _, ok := merged.vals[k]; !ok {
					merged.keys = append(merged.keys, k)
				}
				merged.vals[k] = props.get(k)
			}
		}
		for _, req := range asList(p.get("required")) {
			required = append(required, str(req))
		}
	}
	return merged, required
}

func (r *renderer) errorCodes(ops []operation) {
	r.printf("### Errors\n\n")
	errSchema := asMap(asMap(asMap(r.spec.get("components")).get("schemas")).get("Error"))
	errObj := asMap(asMap(errSchema.get("properties")).get("error"))
	codes := asList(asMap(asMap(errObj.get("properties")).get("code")).get("enum"))
	if len(codes) == 0 {
		r.fail("components.schemas.Error has no error.code enum")
		return
	}
	quoted := make([]string, len(codes))
	for i, c := range codes {
		quoted[i] = "`" + str(c) + "`"
	}
	r.printf("Every error response has an `Error` body, `{\"error\":{\"code\":\"...\",\"message\":\"...\"}}`. The `code` is one of %s. Match on `code`; `message` is free text.\n\n", strings.Join(quoted, ", "))

	// Which operations return each error status.
	type use struct {
		meaning string
		ops     []string
	}
	byStatus := map[string]*use{}
	var statuses []string
	for _, o := range ops {
		responses := asMap(o.op.get("responses"))
		for _, status := range keysOf(responses) {
			if status < "400" { // only error statuses
				continue
			}
			u, ok := byStatus[status]
			if !ok {
				u = &use{meaning: str(r.resolve(responses.get(status)).get("description"))}
				byStatus[status] = u
				statuses = append(statuses, status)
			}
			u.ops = append(u.ops, fmt.Sprintf("`%s %s`", o.method, o.path))
		}
	}
	slices.Sort(statuses)
	r.printf("| Status | Meaning | Returned by |\n| --- | --- | --- |\n")
	for _, s := range statuses {
		u := byStatus[s]
		by := strings.Join(u.ops, ", ")
		if len(u.ops) == len(ops) {
			by = "every endpoint"
		}
		r.printf("| %s | %s | %s |\n", s, cell(u.meaning), by)
	}
	r.printf("\n")
}

// resolve follows a local $ref ("#/components/...") to what it names.
func (r *renderer) resolve(v any) *yamlMap {
	m := asMap(v)
	ref, ok := m.get("$ref").(string)
	if !ok {
		return m
	}
	if !strings.HasPrefix(ref, "#/") {
		r.fail("$ref %q is not local", ref)
		return nil
	}
	var cur any = r.spec
	for _, tok := range strings.Split(ref[2:], "/") {
		cur = asMap(cur).get(strings.ReplaceAll(strings.ReplaceAll(tok, "~1", "/"), "~0", "~"))
	}
	target := asMap(cur)
	if target == nil {
		r.fail("$ref %q points nowhere", ref)
	}
	return target
}

// typeOf renders a schema's type for a table cell: a component name for a
// $ref, "X or null" for nullable types, "array of X", enums and, when
// detail is set, bounds, defaults and examples.
func (r *renderer) typeOf(s *yamlMap, detail bool) string {
	if s == nil {
		return "any"
	}
	if ref, ok := s.get("$ref").(string); ok {
		name := ref[strings.LastIndex(ref, "/")+1:]
		target := r.resolve(s)
		if slices.Contains(typeNames(target), "null") {
			return "`" + name + "` or null"
		}
		return "`" + name + "`"
	}
	if alts := asList(s.get("oneOf")); alts != nil {
		var parts []string
		for _, a := range alts {
			parts = append(parts, r.typeOf(asMap(a), false))
		}
		return strings.Join(parts, " or ")
	}
	if asList(s.get("allOf")) != nil {
		return "object"
	}

	names := typeNames(s)
	nullable := slices.Contains(names, "null")
	names = slices.DeleteFunc(names, func(n string) bool { return n == "null" })
	if nullable && len(names) == 0 {
		return "null"
	}
	var base string
	switch {
	case len(names) == 0:
		base = "any"
	case len(names) == 1 && names[0] == "array":
		base = "array of " + r.typeOf(asMap(s.get("items")), false)
	case len(names) == 1 && names[0] == "object":
		base = "object"
		if ap := asMap(s.get("additionalProperties")); ap != nil {
			base = "object of " + r.typeOf(ap, false)
		}
	default:
		base = strings.Join(names, " or ")
	}
	if f := str(s.get("format")); f != "" {
		base += " (" + f + ")"
	}
	if enum := asList(s.get("enum")); enum != nil {
		vals := make([]string, len(enum))
		for i, e := range enum {
			vals[i] = "`" + str(e) + "`"
		}
		base += ": " + strings.Join(vals, ", ")
	}
	if detail {
		var extra []string
		lo, hasLo := s.vals["minimum"]
		hi, hasHi := s.vals["maximum"]
		switch {
		case hasLo && hasHi:
			extra = append(extra, fmt.Sprintf("%s to %s", str(lo), str(hi)))
		case hasLo:
			extra = append(extra, "at least "+str(lo))
		case hasHi:
			extra = append(extra, "at most "+str(hi))
		}
		if p := str(s.get("pattern")); p != "" {
			extra = append(extra, "pattern `"+p+"`")
		}
		if d, ok := s.vals["default"]; ok {
			extra = append(extra, "default `"+str(d)+"`")
		}
		if e, ok := s.vals["example"]; ok {
			extra = append(extra, "example `"+str(e)+"`")
		}
		if len(extra) > 0 {
			base += "; " + strings.Join(extra, "; ")
		}
	}
	if nullable {
		base += " or null"
	}
	return base
}

func typeNames(s *yamlMap) []string {
	switch t := s.get("type").(type) {
	case string:
		return []string{t}
	case []any:
		out := make([]string, 0, len(t))
		for _, v := range t {
			out = append(out, str(v))
		}
		return out
	}
	return nil
}

// keysOf returns m's keys in document order; nil for a missing mapping.
func keysOf(m *yamlMap) []string {
	if m == nil {
		return nil
	}
	return m.keys
}

func asMap(v any) *yamlMap {
	m, _ := v.(*yamlMap)
	return m
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

func str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return string(x)
	case bool:
		if x {
			return "true"
		}
		return "false"
	default:
		return fmt.Sprintf("%v", x)
	}
}

// cell makes text safe for one Markdown table cell: one line, no bare
// pipes.
func cell(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.ReplaceAll(s, "|", `\|`)
}
