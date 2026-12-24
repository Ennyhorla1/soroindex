package api

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/jsonschema"
)

// The published response schemas live in docs/schemas (one per response
// type, plus the error shape) and are served on the docs site. These
// tests hold them to what the server actually sends: every golden
// snapshot, every response FuzzRouter provokes and every upgrade event
// must validate (#313). internal/apiref checks the same files against
// docs/openapi.yaml.

const schemaDir = "../../docs/schemas"

// responseSchemas maps a schema name (its file name without
// ".schema.json") to the compiled schema in both forms.
type responseSchemas map[string]compiledSchema

type compiledSchema struct {
	// published is the file as integrators get it. Objects allow
	// properties it does not list, so a field added later does not break
	// a client that validates.
	published *jsonschema.Schema
	// closed is the same schema with additionalProperties false on every
	// object that lists its properties. Tests validate against it, so a
	// field the server sends but the schema does not document fails here
	// rather than shipping undocumented.
	closed *jsonschema.Schema
}

var (
	loadSchemasOnce sync.Once
	loadedSchemas   responseSchemas
	loadSchemasErr  error
)

// publishedSchemas compiles every file in docs/schemas once per test
// binary; the fuzz target calls it on every input.
func publishedSchemas(tb testing.TB) responseSchemas {
	tb.Helper()
	loadSchemasOnce.Do(func() { loadedSchemas, loadSchemasErr = compileSchemaDir(schemaDir) })
	if loadSchemasErr != nil {
		tb.Fatal(loadSchemasErr)
	}
	return loadedSchemas
}

func compileSchemaDir(dir string) (responseSchemas, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.schema.json"))
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, errNoSchemas
	}
	out := responseSchemas{}
	for _, p := range paths {
		raw, err := os.ReadFile(p) // #nosec G304 -- paths come from a fixed glob of the repository's docs/schemas
		if err != nil {
			return nil, err
		}
		published, err := jsonschema.Compile(raw)
		if err != nil {
			return nil, schemaFileError{p, err}
		}
		closedRaw, err := closeObjects(raw)
		if err != nil {
			return nil, schemaFileError{p, err}
		}
		closed, err := jsonschema.Compile(closedRaw)
		if err != nil {
			return nil, schemaFileError{p, err}
		}
		out[strings.TrimSuffix(filepath.Base(p), ".schema.json")] = compiledSchema{published: published, closed: closed}
	}
	return out, nil
}

type schemaFileError struct {
	path string
	err  error
}

func (e schemaFileError) Error() string { return e.path + ": " + e.err.Error() }

type schemaError string

func (e schemaError) Error() string { return string(e) }

const errNoSchemas = schemaError("no *.schema.json files in docs/schemas")

// closeObjects sets additionalProperties to false on every subschema that
// lists properties and says nothing about additional ones.
func closeObjects(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	var walk func(any)
	walk = func(v any) {
		switch n := v.(type) {
		case map[string]any:
			if _, ok := n["properties"]; ok {
				if _, set := n["additionalProperties"]; !set {
					n["additionalProperties"] = false
				}
			}
			for _, child := range n {
				walk(child)
			}
		case []any:
			for _, child := range n {
				walk(child)
			}
		}
	}
	walk(doc)
	return json.Marshal(doc)
}

// checkAgainstSchema validates body against the closed form of the named
// schema, reporting every violation.
func checkAgainstSchema(tb testing.TB, schemas responseSchemas, name string, body []byte) {
	tb.Helper()
	s, ok := schemas[name]
	if !ok {
		tb.Fatalf("no published schema %q in docs/schemas", name)
	}
	errs, err := s.closed.ValidateJSON(body)
	if err != nil {
		tb.Fatalf("response is not JSON: %v\n%s", err, body)
	}
	if len(errs) > 0 {
		msgs := make([]string, len(errs))
		for i, e := range errs {
			msgs[i] = e.Error()
		}
		tb.Fatalf("response does not match docs/schemas/%s.schema.json:\n  %s\nbody: %s", name, strings.Join(msgs, "\n  "), body)
	}
}

// snapshotSchemas names the schema each golden snapshot must match, by file
// name prefix. A snapshot no rule covers fails
// TestSnapshotsMatchPublishedSchemas, so a new snapshot cannot skip the
// check.
var snapshotSchemas = []struct{ prefix, schema string }{
	{"contracts_lookup", "contract-lookup"},
	{"contracts_", "contract-page"},
	{"contract_", "contract-detail"},
	{"history_", "contract-history"},
	{"wasm_", "wasm-detail"},
	{"networks", "networks"},
	{"seps", "sep-page"},
	{"stats_toolchains", "toolchain-stats"},
	{"stats_history", "stats-history"},
	{"stats", "stats"},
	{"health", "health"},
	{"rules", "rules"},
	{"error_", "error"},
}

func schemaForSnapshot(name string) string {
	for _, r := range snapshotSchemas {
		if strings.HasPrefix(name, r.prefix) {
			return r.schema
		}
	}
	return ""
}

// TestSnapshotsMatchPublishedSchemas validates every golden API snapshot
// against its published schema, with undocumented fields rejected.
func TestSnapshotsMatchPublishedSchemas(t *testing.T) {
	schemas := publishedSchemas(t)
	paths, err := filepath.Glob(filepath.Join(snapshotDir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no golden snapshots found")
	}
	used := map[string]bool{}
	for _, p := range paths {
		name := filepath.Base(p)
		t.Run(name, func(t *testing.T) {
			schema := schemaForSnapshot(name)
			if schema == "" {
				t.Fatalf("no published schema is mapped to snapshot %s; add it to snapshotSchemas", name)
			}
			used[schema] = true
			body, err := os.ReadFile(p) // #nosec G304 -- paths come from a fixed glob of testdata
			if err != nil {
				t.Fatal(err)
			}
			checkAgainstSchema(t, schemas, schema, body)
		})
	}
	// version-change is covered by TestUpgradesSSEStreaming's events, which
	// have no snapshot; every other schema must be exercised here.
	for name := range schemas {
		if name != "version-change" && !used[name] {
			t.Errorf("docs/schemas/%s.schema.json is checked against no golden snapshot", name)
		}
	}
}

// TestPublishedSchemasRejectUndocumentedFields shows the closed form is
// what the tests use: a field the schema does not list fails, while the
// published form accepts it.
func TestPublishedSchemasRejectUndocumentedFields(t *testing.T) {
	schemas := publishedSchemas(t)
	body := []byte(`{"status":"ok","network":"testnet","last_ledger":1,"latest_ledger":1,"lag":0,"last_protocol":null,"surprise":true}`)
	if errs, err := schemas["health"].published.ValidateJSON(body); err != nil || len(errs) != 0 {
		t.Fatalf("published health schema rejected an extra field: %v %v", err, errs)
	}
	errs, err := schemas["health"].closed.ValidateJSON(body)
	if err != nil {
		t.Fatal(err)
	}
	if len(errs) != 1 || errs[0].InstancePath != "/surprise" {
		t.Fatalf("closed health schema: want one error naming the undocumented field, got %v", errs)
	}
}

// TestPublishedSchemasShareDefinitions: each schema file is self-contained,
// so a definition used by several files (ContractSummary, ClaimDetail, ...)
// is repeated in each. The copies must be identical, or one endpoint's
// schema would document a shape another endpoint does not send.
func TestPublishedSchemasShareDefinitions(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join(schemaDir, "*.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	firstSeen := map[string]string{} // definition name -> file it was first read from
	defs := map[string]any{}
	sort.Strings(paths)
	for _, p := range paths {
		raw, err := os.ReadFile(p) // #nosec G304 -- fixed glob of docs/schemas
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			ID   string         `json:"$id"`
			Defs map[string]any `json:"$defs"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if want := "https://soroban-cii.github.io/soroindex/latest/schemas/" + filepath.Base(p); doc.ID != want {
			t.Errorf("%s: $id = %q, want %q (where the docs site serves it)", p, doc.ID, want)
		}
		for name, def := range doc.Defs {
			if prev, ok := defs[name]; ok {
				if !reflect.DeepEqual(prev, def) {
					t.Errorf("$defs/%s in %s differs from the copy in %s", name, filepath.Base(p), firstSeen[name])
				}
				continue
			}
			defs[name], firstSeen[name] = def, filepath.Base(p)
		}
	}
}
