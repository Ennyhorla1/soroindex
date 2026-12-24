package apiref

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Operation is what the API tests need to know about one operation in
// docs/openapi.yaml.
type Operation struct {
	// Method is upper case ("GET"); Path is the spec's path ("/v1/contracts/{id}").
	Method, Path string
	// QueryParams are the query parameters the operation declares, sorted.
	QueryParams []string
	// ResponseFields are the top-level properties of the 200 application/json
	// body, sorted: the union over the alternatives of a oneOf. Empty when
	// the 200 response has no JSON body.
	ResponseFields []string
	// RequiredFields are the properties a single (non-oneOf) 200 JSON body
	// must contain, sorted.
	RequiredFields []string
}

// Operations returns every operation in the spec, in document order, with
// $ref parameters and schemas followed.
func Operations(specYAML []byte) ([]Operation, error) {
	v, err := parseYAML(specYAML)
	if err != nil {
		return nil, fmt.Errorf("docs/openapi.yaml: %w", err)
	}
	spec, ok := v.(*yamlMap)
	if !ok {
		return nil, errors.New("docs/openapi.yaml: top level is not a mapping")
	}
	r := &renderer{spec: spec}
	var ops []Operation
	paths := asMap(spec.get("paths"))
	for _, p := range paths.keys {
		item := asMap(paths.get(p))
		for _, m := range httpMethods {
			op := asMap(item.get(m))
			if op == nil {
				continue
			}
			o := Operation{Method: strings.ToUpper(m), Path: p}
			params := append(slices.Clone(asList(item.get("parameters"))), asList(op.get("parameters"))...)
			for _, raw := range params {
				if param := r.resolve(raw); param != nil && str(param.get("in")) == "query" {
					o.QueryParams = append(o.QueryParams, str(param.get("name")))
				}
			}
			slices.Sort(o.QueryParams)
			o.ResponseFields, o.RequiredFields = r.jsonBody(asMap(op.get("responses")))
			ops = append(ops, o)
		}
	}
	if len(r.errs) > 0 {
		return nil, fmt.Errorf("docs/openapi.yaml: %w", errors.Join(r.errs...))
	}
	return ops, nil
}

// jsonBody returns the top-level properties of the 200 JSON response and,
// when the body is one schema, which of them are required.
func (r *renderer) jsonBody(responses *yamlMap) (fields, required []string) {
	resp := r.resolve(responses.get("200"))
	media := asMap(asMap(resp.get("content")).get("application/json"))
	if media == nil {
		return nil, nil
	}
	schema := r.resolve(media.get("schema"))
	if schema == nil {
		return nil, nil
	}
	branches := []*yamlMap{schema}
	if alts := asList(schema.get("oneOf")); alts != nil {
		branches = nil
		for _, a := range alts {
			branches = append(branches, r.resolve(a))
		}
	}
	for _, b := range branches {
		if b == nil {
			continue
		}
		props, req := r.fields(b)
		for _, k := range props.keys {
			if !slices.Contains(fields, k) {
				fields = append(fields, k)
			}
		}
		if len(branches) == 1 {
			required = req
		}
	}
	slices.Sort(fields)
	slices.Sort(required)
	return fields, required
}
