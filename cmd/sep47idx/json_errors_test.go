package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/clierr"
)

// catalogExits maps each catalog code to the exit status it promises, so a
// failed run can be checked against the catalog rather than a literal.
func catalogExits() map[string]int {
	exits := map[string]int{}
	for _, e := range clierr.Catalog() {
		exits[e.Code] = e.Exit
	}
	return exits
}

// assertJSONFailure checks one failed run: nothing on stdout, exactly one JSON
// error line on stderr, a catalogued code, and the exit status the catalog
// gives that code.
func assertJSONFailure(t *testing.T, exits map[string]int, code int, stdout, stderr string) errorBody {
	t.Helper()
	if code == exitOK {
		t.Fatalf("exit = 0, want a failure (stderr %q)", stderr)
	}
	if stdout != "" {
		t.Errorf("failed run wrote stdout: %q", stdout)
	}
	body := decodeError(t, stderr)
	want, ok := exits[body.Error.Code]
	if !ok {
		t.Fatalf("code %q is not in the error catalog (%s)", body.Error.Code, body.Error.Message)
	}
	if code != want {
		t.Errorf("exit = %d, but the catalog gives %q exit %d (%s)", code, body.Error.Code, want, body.Error.Message)
	}
	return body
}

func TestEveryCommandRejectsAnUnknownFlagAsJSON(t *testing.T) {
	t.Setenv("SEP47IDX_DB", "")
	exits := catalogExits()
	for _, name := range commandNames() {
		t.Run(name+" reports bad_request as one JSON line", func(t *testing.T) {
			var out, stderr bytes.Buffer
			code := run([]string{name, "--no-such-flag", "--json"}, &out, &stderr)
			body := assertJSONFailure(t, exits, code, out.String(), stderr.String())
			if body.Error.Code != "bad_request" {
				t.Errorf("code = %q, want bad_request (%s)", body.Error.Code, body.Error.Message)
			}
		})
	}
}

// failuresPastFlags drives each command into an error after its flags parse,
// including the paths that used to print plain text with --json. Every
// command needs at least one entry; the test below fails for a command
// without one, so a new command cannot skip the check.
func failuresPastFlags(t *testing.T) map[string][][]string {
	missingWasm := filepath.Join(t.TempDir(), "missing.wasm")
	missingConfig := filepath.Join(t.TempDir(), "missing.json")
	return map[string][][]string{
		"backup":      {{"--json"}},
		"bootstrap":   {{"--json"}},
		"check":       {{"--sample", "0", "--json"}},
		"completion":  {{"--json"}, {"powershell", "--json"}},
		"config":      {{"--json"}, {"check", "--json"}, {"check", missingConfig, "--json"}},
		"contract":    {{"not-a-contract", "--json"}},
		"diff":        {{"--json"}},
		"doctor":      {{"extra", "--json"}},
		"export":      {{"--json"}},
		"gap":         {{"--sep", "0", "--json"}},
		"health":      {{"--url", "http://127.0.0.1:1/v1/health", "--timeout", "2s", "--json"}, {"--url", "http://[::1", "--json"}},
		"inspect":     {{missingWasm, "--json"}},
		"maintenance": {{"extra", "--json"}},
		"migrate":     {{"--json"}, {"--status", "--dry-run", "--json"}},
		"phase0":      {{"--max-wasm-bytes", "0", "--json"}},
		"query":       {{"--limit", "0", "--json"}},
		"rules":       {{"--json"}, {"check", filepath.Join(t.TempDir(), "missing.json"), "--json"}},
		"seed":        {{"--json"}},
		"serve":       {{"--wait-for-db", "-1s", "--json"}},
		"stats":       {{"extra", "--json"}},
		"sync":        {{"--start-ledger", "9", "--stop-ledger", "5", "--json"}, {"--max-wasm-bytes", "0", "--json"}},
		"version":     {{"extra", "--json"}},
		"wasm":        {{"not-a-hash", "--json"}},
		"watch":       {{"--contract", "not-a-contract", "--json"}},
	}
}

func TestEveryCommandFailsAsJSONPastFlagParsing(t *testing.T) {
	t.Setenv("SEP47IDX_DB", "")
	exits := catalogExits()
	cases := failuresPastFlags(t)
	for _, name := range commandNames() {
		argSets, ok := cases[name]
		if !ok {
			t.Errorf("command %q has no failure case in failuresPastFlags; add one so its error paths stay JSON", name)
			continue
		}
		for _, args := range argSets {
			t.Run(name+" "+strings.Join(args, " ")+" writes one catalogued JSON error", func(t *testing.T) {
				var out, stderr bytes.Buffer
				code := run(append([]string{name}, args...), &out, &stderr)
				assertJSONFailure(t, exits, code, out.String(), stderr.String())
			})
		}
	}
	for name := range cases {
		if _, ok := commands[name]; !ok {
			t.Errorf("failuresPastFlags lists %q, which is not a command", name)
		}
	}
}

func TestNoCommandHonoursTheJSONEnvironment(t *testing.T) {
	t.Setenv("SEP47IDX_JSON", "1")
	var out, stderr bytes.Buffer
	code := run(nil, &out, &stderr)
	if body := assertJSONFailure(t, catalogExits(), code, out.String(), stderr.String()); body.Error.Code != "bad_request" {
		t.Errorf("code = %q, want bad_request", body.Error.Code)
	}
}

// TestOnlyFailFormatsCommandErrors fails when a command file prints a
// diagnostic with errorf instead of returning through fail, the one function
// that honours --json and the catalog's exit status.
func TestOnlyFailFormatsCommandErrors(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, path := range files {
		// errors.go defines fail; main.go prints usage when JSON was not asked for.
		if strings.HasSuffix(path, "_test.go") || path == "errors.go" || path == "main.go" {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "errorf" {
				t.Errorf("%s calls errorf; return fail(...) so --json and the exit status are honoured", fset.Position(call.Pos()))
			}
			return true
		})
	}
}

// TestBadConfigValuesAreBadRequest covers values config rejects after flag
// parsing: they are bad input, so a JSON consumer must not see internal.
func TestBadConfigValuesAreBadRequest(t *testing.T) {
	exits := catalogExits()
	cases := []struct {
		name string
		env  map[string]string
		args []string
	}{
		{"a non-positive --rpc-concurrency", nil, []string{"stats", "--rpc-concurrency", "0", "--json"}},
		{"an RPC header name without a value", nil, []string{"stats", "--rpc-header-name", "Authorization", "--json"}},
		{"an unparseable environment value", map[string]string{"SEP47IDX_RPC_TIMEOUT": "soon"}, []string{"stats", "--json"}},
		{"a missing RPC URL", nil, []string{"seed", "--network", "mainnet", "--check", "seed.csv", "--json"}},
	}
	for _, tc := range cases {
		t.Run(tc.name+" is bad_request", func(t *testing.T) {
			t.Setenv("SEP47IDX_DB", "")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			var out, stderr bytes.Buffer
			code := run(tc.args, &out, &stderr)
			body := assertJSONFailure(t, exits, code, out.String(), stderr.String())
			if body.Error.Code != "bad_request" {
				t.Errorf("code = %q, want bad_request (%s)", body.Error.Code, body.Error.Message)
			}
		})
	}
}
