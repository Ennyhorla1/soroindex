package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/stellar/go-stellar-sdk/strkey"

	"github.com/Soroban-CII/soroindex/internal/store"
)

// leaksInternals checks that a response body does not expose file paths,
// raw SQL text, or Go type names (e.g. from an unhandled panic recovery).
var leaksInternals = []string{
	"sql:", "sqlite", ".go:", "runtime/", "goroutine ", "panic:",
	"SELECT ", "INSERT ", "WHERE ", "FROM ",
	"github.com/", "internal/",
}

// containsHTTPSep returns true for any rune that would break httptest.NewRequest
// URL parsing: space, control characters, DEL (RFC 7230 request-target rules).
func containsHTTPSep(s string) bool {
	for _, c := range s {
		if c <= ' ' || c == 0x7F {
			return true
		}
	}
	return false
}

func bodyLeaksInternals(body string) string {
	up := strings.ToUpper(body)
	for _, needle := range leaksInternals {
		if strings.Contains(up, strings.ToUpper(needle)) {
			return needle
		}
	}
	return ""
}

// leakCheckedBody is the part of a 200 body the leak check reads. A rule
// file's source is prose the maintainers wrote into rules/sep-NNNN.json
// ("quoted from its Events section"), published on purpose, so GET /v1/rules
// is checked with it blanked; every other field stays checked.
func leakCheckedBody(tb testing.TB, pattern, body string) string {
	tb.Helper()
	if pattern != "GET /v1/rules" {
		return body
	}
	var r RulesResponse
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		tb.Fatalf("GET /v1/rules body: %v", err)
	}
	for i := range r.Rules {
		r.Rules[i].Source = ""
	}
	out, err := json.Marshal(r)
	if err != nil {
		tb.Fatal(err)
	}
	return string(out)
}

func newFuzzServer(tb testing.TB) *Server {
	tb.Helper()
	ctx := context.Background()
	path := filepath.Join(tb.TempDir(), "fuzz.db")
	w, err := store.Open(ctx, path, store.Options{Passphrase: "test"})
	if err != nil {
		tb.Fatal(err)
	}
	if err := w.Close(); err != nil {
		tb.Fatal(err)
	}
	ro, err := store.Open(ctx, path, store.Options{Passphrase: "test", ReadOnly: true})
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = ro.Close() })
	s, err := New(Options{Store: ro, Network: "testnet", RPC: tip{sequence: 10}})
	if err != nil {
		tb.Fatal(err)
	}
	return s
}

// fuzzRequest sends GET path. Callers path-escape fuzzed segments, so any
// fuzzed value reaches the router as data instead of making NewRequest panic
// on an invalid escape such as "%0X".
func fuzzRequest(s *Server, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w
}

// acceptableStatus returns true for any status code this endpoint is
// documented to produce.
func acceptableStatus(code int) bool {
	switch code {
	case 200, 301, 302, 307, 308, 400, 404, 405, 429:
		return true
	}
	return false
}

func checkResponse(t *testing.T, body string, code int) {
	t.Helper()
	if !acceptableStatus(code) {
		t.Errorf("unexpected status %d, body: %s", code, body)
	}
	if code != 200 {
		return
	}
	if !json.Valid([]byte(body)) {
		t.Errorf("non-JSON 200 body: %s", body)
	}
	if needle := bodyLeaksInternals(body); needle != "" {
		t.Errorf("response leaks internal detail %q in: %s", needle, body)
	}
}

// FuzzContractsQueryParams fuzzes every recognised query-parameter value
// on GET /v1/contracts. Each parameter is exercised independently so a
// single bad value cannot hide a second.
func FuzzContractsQueryParams(f *testing.F) {
	s := newFuzzServer(f)

	params := []string{
		"implements=", "implements_any=", "tier=", "kind=",
		"limit=", "cursor=", "expiring_before=", "sac_asset=", "matched_version=",
	}
	// Seed corpus: values that are always valid or always invalid.
	seeds := []string{
		"41", "41,46", "0", "-1", "declared", "inferred", "wasm", "sac",
		"native", "USDC:GA", "sep41-v0.5.2", "sep41-v9.9.9",
		"wasm_ref", "1", "500", "501", "abc", "", "%27+OR+1%3D1--",
		strings.Repeat("a", 1000),
	}
	for _, p := range params {
		for _, v := range seeds {
			f.Add(p + v)
		}
	}

	f.Fuzz(func(t *testing.T, raw string) {
		if !utf8.ValidString(raw) || containsHTTPSep(raw) {
			t.Skip()
		}
		w := fuzzRequest(s, "/v1/contracts?"+raw)
		checkResponse(t, w.Body.String(), w.Code)
	})
}

// FuzzContractByID fuzzes the contract ID path segment.
func FuzzContractByID(f *testing.F) {
	s := newFuzzServer(f)

	f.Add("CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAACHTU") // valid strkey
	f.Add("not-a-strkey")
	f.Add("")
	f.Add(strings.Repeat("C", 60))
	f.Add("';DROP-TABLE-contracts;--")

	f.Fuzz(func(t *testing.T, id string) {
		if !utf8.ValidString(id) || containsHTTPSep(id) {
			t.Skip()
		}
		w := fuzzRequest(s, "/v1/contracts/"+url.PathEscape(id))
		checkResponse(t, w.Body.String(), w.Code)
	})
}

// FuzzWasmByHash fuzzes the Wasm hash path segment.
func FuzzWasmByHash(f *testing.F) {
	s := newFuzzServer(f)

	f.Add("1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96") // valid hex
	f.Add("not-hex")
	f.Add("")
	f.Add(strings.Repeat("a", 64))
	f.Add(strings.Repeat("Z", 64))

	f.Fuzz(func(t *testing.T, hash string) {
		if !utf8.ValidString(hash) || containsHTTPSep(hash) {
			t.Skip()
		}
		w := fuzzRequest(s, "/v1/wasm/"+url.PathEscape(hash))
		checkResponse(t, w.Body.String(), w.Code)
	})
}

// FuzzContractHistoryID fuzzes the contract ID on the history endpoint.
func FuzzContractHistoryID(f *testing.F) {
	s := newFuzzServer(f)

	f.Add("CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAACHTU")
	f.Add("bad")
	f.Add("")

	f.Fuzz(func(t *testing.T, id string) {
		if !utf8.ValidString(id) || containsHTTPSep(id) {
			t.Skip()
		}
		w := fuzzRequest(s, "/v1/contracts/"+url.PathEscape(id)+"/history")
		checkResponse(t, w.Body.String(), w.Code)
	})
}

// ---------------------------------------------------------------------------
// Whole-router fuzzing (#300)
// ---------------------------------------------------------------------------

// fuzzFixture seeds a small database the router can actually return rows
// from. Fuzzing an empty store exercises the 404 paths and little else: a
// handler that decodes a row, builds an ETag or paginates only runs when there
// is a row to decode.
//
// Takes a testing.TB rather than *testing.T so a fuzz target can build it once
// in its setup, which is what #300 asks for — rebuilding per input would spend
// the whole fuzz budget on SQLite.
func fuzzFixture(tb testing.TB) *Server {
	tb.Helper()
	ctx := context.Background()
	path := filepath.Join(tb.TempDir(), "router-fuzz.db")

	w, err := store.Open(ctx, path, store.Options{Passphrase: "test"})
	if err != nil {
		tb.Fatal(err)
	}
	tx, err := w.Begin(ctx)
	if err != nil {
		tb.Fatal(err)
	}
	for i := byte(1); i <= 3; i++ {
		id := fuzzContractID(tb, i)
		hash := fmt.Sprintf("%064x", i)
		kind := "wasm"
		if i == 3 {
			kind, hash = "sac", ""
		}
		if err := tx.UpsertContract(ctx, store.ContractRow{
			ID: id, Kind: kind, CurrentWasmHash: hash, UpdatedLedger: 100,
		}); err != nil {
			tb.Fatal(err)
		}
		if _, err := tx.SetVersion(ctx, store.Version{
			ContractID: id, WasmHash: hash, FromLedger: 100,
		}); err != nil {
			tb.Fatal(err)
		}
		if hash != "" {
			if err := tx.UpsertWasm(ctx, store.WasmRow{
				Hash: hash, HasMeta: true, HasSpec: true, MetaJSON: "[]",
				ParseStatus: "ok", ParserVersion: "1",
			}); err != nil {
				tb.Fatal(err)
			}
			if err := tx.ReplaceClaims(ctx, hash, "sep47-meta", []store.ClaimRow{{SEP: 41, RawToken: "41"}}); err != nil {
				tb.Fatal(err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		tb.Fatal(err)
	}
	if err := w.Close(); err != nil {
		tb.Fatal(err)
	}

	ro, err := store.Open(ctx, path, store.Options{Passphrase: "test", ReadOnly: true})
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = ro.Close() })

	// The adoption history comes from the fixture report. The committed
	// report's method text is English prose, which the leak check would read
	// as SQL ("scanned from its start"); TestStatsHistoryDefaultsToTheEmbeddedReport
	// checks the committed report against the schema instead.
	s, err := New(Options{Store: ro, Network: "testnet", RPC: tip{sequence: 100}, ReportFS: os.DirFS("testdata/report")})
	if err != nil {
		tb.Fatal(err)
	}
	return s
}

func fuzzContractID(tb testing.TB, n byte) string {
	tb.Helper()
	var raw [32]byte
	raw[31] = n
	id, err := strkey.Encode(strkey.VersionByteContract, raw[:])
	if err != nil {
		tb.Fatal(err)
	}
	return id
}

// routerStatusIsDocumented lists every status the whole stack is documented to
// produce. 500 is deliberately absent: #300's point is that no input may
// produce one.
func routerStatusIsDocumented(code int) bool {
	switch code {
	case 200, 204, 301, 302, 304, 307, 308, 400, 404, 405, 429:
		return true
	}
	return false
}

// documentedErrorShape reports why body is not the documented error envelope,
// or "" when it is. Every error this server returns goes through writeError,
// so {"error":{"code","message"}} with both fields populated is the whole
// contract — including the mux catch-all and the non-GET rejection, which is
// why a fuzzed method or path cannot produce net/http's plain-text 404/405.
func documentedErrorShape(body string) string {
	var envelope struct {
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &envelope); err != nil {
		return "body is not JSON: " + err.Error()
	}
	switch {
	case envelope.Error == nil:
		return `missing the "error" object`
	case envelope.Error.Code == "":
		return "empty error.code"
	case envelope.Error.Message == "":
		return "empty error.message"
	}
	return ""
}

// validHTTPToken reports whether s is a usable method name. httptest.NewRequest
// panics on anything else, and that panic is the harness refusing to build a
// request, not the server mishandling one — so these inputs are skipped rather
// than counted as findings.
func validHTTPToken(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for _, c := range s {
		if c > unicode.MaxASCII || !strings.ContainsRune(
			"!#$%&'*+-.^_`|~0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz", c,
		) {
			return false
		}
	}
	return true
}

// FuzzRouter sends arbitrary methods, paths, query strings and headers through
// the complete handler stack — dispatch, CORS, network selection, rate
// limiting, ETags and the handlers themselves — against a seeded database
// (#300).
//
// The per-parameter targets above fuzz one decoder at a time and cannot reach
// bugs that live in how the layers combine: a header that changes which branch
// a handler takes, a method that reaches a handler that assumed GET, a path
// that routes somewhere its query string does not belong.
//
// The handler is built once, in the setup, and every input reuses it. That is
// both what #300 asks for and what makes the target useful: rebuilding a
// SQLite fixture per input would spend the entire fuzz budget on setup, and
// reuse means state carried between requests (the rate limiter, any cache) is
// exercised rather than reset away.
func FuzzRouter(f *testing.F) {
	s := fuzzFixture(f)
	schemas := publishedSchemas(f)
	knownID := fuzzContractID(f, 1)

	seeds := []struct {
		method, path, query, headerName, headerValue string
	}{
		{"GET", "/v1/contracts", "limit=10", "Accept", "application/json"},
		{"GET", "/v1/contracts", "ids=" + knownID, "If-None-Match", `"x"`},
		{"GET", "/v1/contracts/" + knownID, "", "Origin", "https://example.test"},
		{"GET", "/v1/contracts/" + knownID + "/history", "limit=1", "Accept-Encoding", "gzip"},
		{"GET", "/v1/wasm/" + fmt.Sprintf("%064x", 1), "", "", ""},
		{"GET", "/v1/seps", "", "", ""},
		{"GET", "/v1/stats", "network=testnet", "", ""}, // #383: keep queued-fetch fields in the published response schema.
		{"GET", "/v1/stats/toolchains", "", "", ""},
		{"GET", "/v1/stats/history", "", "If-None-Match", "*"},
		{"GET", "/v1/health", "", "", ""},
		{"GET", "/v1/rules", "", "", ""},
		{"OPTIONS", "/v1/contracts", "", "Access-Control-Request-Method", "GET"},
		{"POST", "/v1/contracts", "", "Content-Type", "application/json"},
		{"GET", "/nope", "", "", ""},
		{"GET", "/v1/contracts/", "", "", ""},
		{"GET", "/v1/events/upgrades", "since=1", "Last-Event-ID", "1"},
		{"GET", "/v1/events/upgrades", "sep=41&contract=" + knownID, "Last-Event-ID", "1"},
		// Shapes that have historically broken routers: traversal, a double
		// slash, an encoded NUL, a semicolon query separator.
		{"GET", "/v1/../v1/contracts", "", "", ""},
		{"GET", "//v1//contracts", "", "", ""},
		{"GET", "/v1/contracts/%00", "", "", ""},
		{"GET", "/v1/contracts", "limit=1;limit=2", "", ""},
	}
	for _, seed := range seeds {
		f.Add(seed.method, seed.path, seed.query, seed.headerName, seed.headerValue)
	}

	f.Fuzz(func(t *testing.T, method, path, query, headerName, headerValue string) {
		if !validHTTPToken(method) {
			t.Skip("not a valid HTTP method token")
		}
		if path == "" || path[0] != '/' || containsHTTPSep(path) {
			t.Skip("not a usable request target")
		}
		if !utf8.ValidString(query) || containsHTTPSep(query) {
			t.Skip("query would not survive a request line")
		}
		target := path
		if query != "" {
			target += "?" + query
		}
		// httptest.NewRequest panics on a target it cannot parse — an invalid
		// percent-escape such as "/%" is the common one. That panic is the
		// harness declining to build a request, not the server mishandling
		// one, so parse first and skip what would never reach a real server
		// either: net/http rejects such a request line before any handler.
		if _, err := url.ParseRequestURI(target); err != nil {
			t.Skip("target is not a parseable request-URI")
		}

		req := httptest.NewRequest(method, target, nil)
		if validHTTPToken(headerName) && utf8.ValidString(headerValue) && !strings.ContainsAny(headerValue, "\r\n\x00") {
			req.Header.Set(headerName, headerValue)
		}
		// The route that will serve the request, read before serving it:
		// dispatch rewrites only the query, never the path, so this is the
		// pattern whose published schema a 200 must match.
		_, pattern := s.mux.Handler(req)
		// The SSE endpoint streams until its request context ends, so every
		// request gets a deadline. Without it a single /v1/events/upgrades
		// input hangs the whole fuzz run.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		w := httptest.NewRecorder()
		s.ServeHTTP(w, req.WithContext(ctx))

		code, body := w.Code, w.Body.String()
		if code == http.StatusInternalServerError {
			t.Fatalf("500 for %s %s: %s", method, target, body)
		}
		if !routerStatusIsDocumented(code) {
			t.Fatalf("undocumented status %d for %s %s: %s", code, method, target, body)
		}
		// 204 and 304 carry no body by definition.
		if code == http.StatusNoContent || code == http.StatusNotModified {
			if body != "" {
				t.Errorf("status %d carried a body: %s", code, body)
			}
			return
		}
		if code >= 400 {
			if why := documentedErrorShape(body); why != "" {
				t.Fatalf("error response for %s %s is not the documented shape (%s): %s",
					method, target, why, body)
			}
			checkAgainstSchema(t, schemas, "error", []byte(body))
			return
		}
		if code != http.StatusOK {
			return // a redirect, which has no body contract
		}
		// SSE is the one 200 that is not JSON; its content type says so.
		// Each event's data is one JSON VersionChange.
		if strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") {
			for _, line := range strings.Split(body, "\n") {
				if data, ok := strings.CutPrefix(line, "data: "); ok {
					checkAgainstSchema(t, schemas, "version-change", []byte(data))
				}
			}
			return
		}
		if !json.Valid([]byte(body)) {
			t.Fatalf("non-JSON 200 for %s %s: %s", method, target, body)
		}
		if needle := bodyLeaksInternals(leakCheckedBody(t, pattern, body)); needle != "" {
			t.Fatalf("200 for %s %s leaks internal detail %q: %s", method, target, needle, body)
		}
		schema := routeSchema(pattern, body)
		if schema == "" {
			t.Fatalf("200 for %s %s from route %q, which has no published schema: %s", method, target, pattern, body)
		}
		checkAgainstSchema(t, schemas, schema, []byte(body))
	})
}

// routeSchema names the published schema a 200 from the mux pattern must
// match. GET /v1/contracts serves two shapes: a lookup (ids=...) carries
// not_found, which a page never has.
func routeSchema(pattern, body string) string {
	switch pattern {
	case "GET /v1/contracts", "GET /contracts":
		var probe map[string]json.RawMessage
		if json.Unmarshal([]byte(body), &probe) == nil {
			if _, lookup := probe["not_found"]; lookup {
				return "contract-lookup"
			}
		}
		return "contract-page"
	case "GET /v1/contracts/{id}":
		return "contract-detail"
	case "GET /v1/contracts/{id}/history":
		return "contract-history"
	case "GET /v1/wasm/{hash}":
		return "wasm-detail"
	case "GET /v1/networks":
		return "networks"
	case "GET /v1/seps":
		return "sep-page"
	case "GET /v1/stats":
		return "stats"
	case "GET /v1/stats/toolchains":
		return "toolchain-stats"
	case "GET /v1/stats/history":
		return "stats-history"
	case "GET /v1/health":
		return "health"
	case "GET /v1/rules":
		return "rules"
	}
	return ""
}
