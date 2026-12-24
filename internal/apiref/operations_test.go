package apiref

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

const operationsSpec = `openapi: 3.1.0
paths:
  /v1/things/{id}:
    parameters:
      - $ref: "#/components/parameters/Network"
    get:
      parameters:
        - name: id
          in: path
        - name: limit
          in: query
      responses:
        "200":
          content:
            application/json:
              schema:
                $ref: "#/components/schemas/Thing"
  /v1/either:
    get:
      responses:
        "200":
          content:
            application/json:
              schema:
                oneOf:
                  - $ref: "#/components/schemas/Thing"
                  - type: object
                    required: [other]
                    properties:
                      other:
                        type: string
  /v1/stream:
    get:
      responses:
        "200":
          content:
            text/event-stream:
              schema:
                type: string
components:
  parameters:
    Network:
      name: network
      in: query
  schemas:
    Thing:
      type: object
      required: [name, id]
      properties:
        id:
          type: string
        name:
          type: string
        note:
          type: string
`

// TestOperations: query parameters from the path item and the operation
// ($ref followed, path parameters left out), the 200 JSON body's fields and,
// for a single schema, its required ones; a oneOf gives the union of fields
// and no required set; a non-JSON 200 gives neither.
func TestOperations(t *testing.T) {
	ops, err := Operations([]byte(operationsSpec))
	if err != nil {
		t.Fatal(err)
	}
	want := []Operation{
		{Method: "GET", Path: "/v1/things/{id}", QueryParams: []string{"limit", "network"},
			ResponseFields: []string{"id", "name", "note"}, RequiredFields: []string{"id", "name"}},
		{Method: "GET", Path: "/v1/either", ResponseFields: []string{"id", "name", "note", "other"}},
		{Method: "GET", Path: "/v1/stream"},
	}
	if !reflect.DeepEqual(ops, want) {
		t.Fatalf("Operations =\n%+v\nwant\n%+v", ops, want)
	}
}

func TestOperationsRejectsABadSpec(t *testing.T) {
	for name, tc := range map[string]struct{ spec, want string }{
		"a list at the top level":    {"- a\n- b\n", "top level is not a mapping"},
		"a $ref that points nowhere": {strings.Replace(operationsSpec, `$ref: "#/components/schemas/Thing"`, `$ref: "#/components/schemas/Missing"`, 1), "points nowhere"},
		"a $ref that is not local":   {strings.Replace(operationsSpec, `$ref: "#/components/parameters/Network"`, `$ref: "other.yaml#/Network"`, 1), "is not local"},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Operations([]byte(tc.spec)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want one containing %q", err, tc.want)
			}
		})
	}
}

// TestOperationsOfTheShippedSpec reads docs/openapi.yaml itself: every
// operation is a GET with a path, and the contracts listing declares its
// filters and network.
func TestOperationsOfTheShippedSpec(t *testing.T) {
	spec, err := os.ReadFile("../../docs/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	ops, err := Operations(spec)
	if err != nil {
		t.Fatal(err)
	}
	var contracts *Operation
	for i, op := range ops {
		if op.Method != "GET" || !strings.HasPrefix(op.Path, "/") {
			t.Errorf("unexpected operation %s %s", op.Method, op.Path)
		}
		if op.Path == "/v1/contracts" {
			contracts = &ops[i]
		}
	}
	if contracts == nil {
		t.Fatal("no GET /v1/contracts in docs/openapi.yaml")
	}
	for _, p := range []string{"implements", "implements_any", "tier", "network", "cursor", "limit"} {
		found := false
		for _, q := range contracts.QueryParams {
			found = found || q == p
		}
		if !found {
			t.Errorf("GET /v1/contracts does not declare %q: %v", p, contracts.QueryParams)
		}
	}
}
