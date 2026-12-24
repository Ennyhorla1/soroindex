package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/apiref"
)

const openAPIPath = "../../docs/openapi.yaml"

func loadOperations(t *testing.T) map[string]apiref.Operation {
	t.Helper()
	spec, err := os.ReadFile(openAPIPath) // #nosec G304 -- fixed path in the repository
	if err != nil {
		t.Fatal(err)
	}
	ops, err := apiref.Operations(spec)
	if err != nil {
		t.Fatal(err)
	}
	byRoute := map[string]apiref.Operation{}
	for _, o := range ops {
		byRoute[o.Method+" "+o.Path] = o
	}
	return byRoute
}

// TestOpenAPIRoutesMatchServer fails on any difference, in either direction,
// between the routes the server registers and the operations in
// docs/openapi.yaml, and between the query parameters each handler accepts
// and the ones the operation declares. Every route accepts network, which
// dispatch removes before the handler runs.
func TestOpenAPIRoutesMatchServer(t *testing.T) {
	spec := loadOperations(t)
	registered := map[string]bool{}
	for _, rt := range (&Server{}).routes() {
		registered[rt.pattern] = true
		op, ok := spec[rt.pattern]
		if !ok {
			t.Errorf("%s is registered by the server but missing from docs/openapi.yaml", rt.pattern)
			continue
		}
		accepted := slices.Clone(rt.query)
		// dispatch answers /v1/networks before a network is chosen and
		// rejects every query parameter, network included (#369).
		if rt.pattern != "GET /v1/networks" {
			accepted = append(accepted, "network")
		}
		want := slices.Sorted(slices.Values(accepted))
		if !slices.Equal(want, op.QueryParams) {
			t.Errorf("%s: the server accepts query parameters %v, docs/openapi.yaml declares %v", rt.pattern, want, op.QueryParams)
		}
	}
	for key := range spec {
		if !registered[key] {
			t.Errorf("%s is in docs/openapi.yaml but the server does not register it", key)
		}
	}
}

// snapshotRoutes names the operation each golden snapshot is a response of,
// by file name prefix, longest prefix first. Error snapshots are shared by
// every operation and are checked by TestSnapshotsMatchPublishedSchemas.
var snapshotRoutes = []struct{ prefix, route string }{
	{"contracts_", "GET /v1/contracts"},
	{"contract_", "GET /v1/contracts/{id}"},
	{"history_", "GET /v1/contracts/{id}/history"},
	{"wasm_", "GET /v1/wasm/{hash}"},
	{"seps", "GET /v1/seps"},
	{"stats_toolchains", "GET /v1/stats/toolchains"},
	{"stats_history", "GET /v1/stats/history"},
	{"stats", "GET /v1/stats"},
	{"health", "GET /v1/health"},
	{"networks", "GET /v1/networks"},
	{"rules", "GET /v1/rules"},
}

// TestOpenAPIResponsesMatchSnapshots checks each golden response against the
// 200 response schema in docs/openapi.yaml: every top-level field must be
// declared, and every field the schema requires must be present.
func TestOpenAPIResponsesMatchSnapshots(t *testing.T) {
	spec := loadOperations(t)
	paths, err := filepath.Glob(filepath.Join(snapshotDir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	checked := map[string]bool{}
	for _, p := range paths {
		name := filepath.Base(p)
		if strings.HasPrefix(name, "error_") {
			continue
		}
		route := ""
		for _, r := range snapshotRoutes {
			if strings.HasPrefix(name, r.prefix) {
				route = r.route
				break
			}
		}
		if route == "" {
			t.Errorf("snapshot %s is mapped to no operation; add it to snapshotRoutes", name)
			continue
		}
		op, ok := spec[route]
		if !ok {
			t.Errorf("%s: %s is not in docs/openapi.yaml", name, route)
			continue
		}
		body, err := os.ReadFile(p) // #nosec G304 -- fixed glob of testdata
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(body, &doc); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		checked[route] = true
		for field := range doc {
			if !slices.Contains(op.ResponseFields, field) {
				t.Errorf("%s: field %q is in the response but not in the 200 schema of %s", name, field, route)
			}
		}
		// A oneOf body (the contracts listing or a bulk lookup) lists no single required set.
		for _, field := range op.RequiredFields {
			if _, ok := doc[field]; !ok {
				t.Errorf("%s: %s requires %q but the response lacks it", name, route, field)
			}
		}
	}
	for route, op := range spec {
		if len(op.ResponseFields) > 0 && !checked[route] && route != "GET /contracts" {
			t.Errorf("no golden snapshot checks the 200 schema of %s", route)
		}
	}
}
