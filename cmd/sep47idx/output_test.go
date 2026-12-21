package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/ingest"
	"github.com/Soroban-CII/soroindex/internal/store"
)

// The CLI's rendering helpers (#302). Scripts depend on this output: the
// doctor's human text is what an operator follows to fix a broken index, and
// exportValue decides what lands in a CSV cell. Both were unreachable from the
// command tests because they are the last step after a real database.

// flakyWriter fails after n successful writes, so each Fprintf in writeDoctor
// can be the one that fails. (main_test.go's failWriter fails immediately,
// which only reaches the first of them.)
type flakyWriter struct {
	ok   int
	errv error
}

func (f *flakyWriter) Write(p []byte) (int, error) {
	if f.ok == 0 {
		return 0, f.errv
	}
	f.ok--
	return len(p), nil
}

func TestWriteDoctor(t *testing.T) {
	report := doctorReport{
		OK:      false,
		Network: "testnet",
		DB:      "/tmp/x.db",
		Checks: []doctorCheck{
			{Name: "database", Status: doctorPass, Detail: "found"},
			{Name: "network", Status: doctorFail, Detail: "passphrase mismatch", Fix: "pass --network mainnet"},
		},
	}

	t.Run("renders one line per check and the fix beneath it", func(t *testing.T) {
		var buf bytes.Buffer
		if err := writeDoctor(&buf, report); err != nil {
			t.Fatalf("writeDoctor: %v", err)
		}
		out := buf.String()
		for _, want := range []string{
			"PASS", "database", "found",
			"FAIL", "network", "passphrase mismatch",
			"fix: pass --network mainnet",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("output is missing %q:\n%s", want, out)
			}
		}
		// A failing report must say so, and name the database, or the
		// operator does not know which index to fix.
		if !strings.Contains(out, "Some checks failed for testnet (/tmp/x.db)") {
			t.Errorf("failing summary missing:\n%s", out)
		}
		if strings.Contains(out, "All checks passed") {
			t.Errorf("a failing report claimed success:\n%s", out)
		}
		// A passing check has no fix line of its own.
		if strings.Count(out, "fix:") != 1 {
			t.Errorf("want exactly one fix line, got:\n%s", out)
		}
	})

	t.Run("a passing report ends with the success line", func(t *testing.T) {
		ok := report
		ok.OK = true
		ok.Checks = []doctorCheck{{Name: "database", Status: doctorPass, Detail: "found"}}
		var buf bytes.Buffer
		if err := writeDoctor(&buf, ok); err != nil {
			t.Fatalf("writeDoctor: %v", err)
		}
		if !strings.Contains(buf.String(), "All checks passed for testnet (/tmp/x.db)") {
			t.Errorf("success summary missing:\n%s", buf.String())
		}
	})

	t.Run("an empty report still renders a summary", func(t *testing.T) {
		var buf bytes.Buffer
		if err := writeDoctor(&buf, doctorReport{OK: true, Network: "testnet", DB: "x"}); err != nil {
			t.Fatalf("writeDoctor: %v", err)
		}
		if !strings.Contains(buf.String(), "All checks passed") {
			t.Errorf("empty report = %q", buf.String())
		}
	})

	// A write failure is reported rather than swallowed: the caller decides
	// the exit code, and a half-written report that exits 0 would tell an
	// operator the index is fine.
	t.Run("a failing writer is reported at every step", func(t *testing.T) {
		want := errors.New("disk full")
		for _, allow := range []int{0, 1, 2} {
			w := &flakyWriter{ok: allow, errv: want}
			if err := writeDoctor(w, report); !errors.Is(err, want) {
				t.Errorf("writeDoctor after %d successful writes = %v, want the writer's error", allow, err)
			}
		}
	})
}

func TestExportValue(t *testing.T) {
	type custom struct{ A int }

	tests := []struct {
		name  string
		value any
		want  string
	}{
		// NULL is an empty field, which docs/cli.md documents per column so
		// an empty cell is never ambiguous.
		{"nil is an empty field", nil, ""},
		{"string", "hello", "hello"},
		{"empty string", "", ""},
		{"bytes become their text", []byte("deadbeef"), "deadbeef"},
		{"empty bytes", []byte{}, ""},
		{"int64", int64(42), "42"},
		{"negative int64", int64(-42), "-42"},
		{"int64 at the boundary", int64(-9223372036854775808), "-9223372036854775808"},
		{"float64", float64(1.5), "1.5"},
		// 'g' with precision -1 round-trips, so a ledger-sized float does not
		// come out in exponential form and lose digits.
		{"float64 without exponent", float64(1234567), "1.234567e+06"},
		{"bool true", true, "true"},
		{"bool false", false, "false"},
		{"an unexpected type falls back to Sprint", custom{A: 1}, fmt.Sprint(custom{A: 1})},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := exportValue(tt.value); got != tt.want {
				t.Errorf("exportValue(%#v) = %q, want %q", tt.value, got, tt.want)
			}
		})
	}
}

func TestParseLedger(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  uint32
		bad   bool
	}{
		{name: "zero", input: "0", want: 0},
		{name: "a ledger", input: "123456", want: 123456},
		{name: "the uint32 maximum", input: "4294967295", want: 4294967295},
		{name: "above uint32", input: "4294967296", bad: true},
		{name: "negative", input: "-1", bad: true},
		{name: "not a number", input: "latest", bad: true},
		{name: "empty", input: "", bad: true},
		{name: "with a space", input: " 1", bad: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseLedger(tt.input)
			if tt.bad {
				if err == nil {
					t.Fatalf("parseLedger(%q) = %d, want an error", tt.input, got)
				}
				if got != 0 {
					t.Errorf("ledger = %d on error, want 0", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseLedger(%q): %v", tt.input, err)
			}
			if got != tt.want {
				t.Errorf("parseLedger(%q) = %d, want %d", tt.input, got, tt.want)
			}
		})
	}
}

// printSeedCheck renders `sep47idx seed --check`. Operators read this before
// trusting a seed file, so each conditional section has to appear only when it
// has something to say — a "hint_mismatch: 0" line would be read as a problem.
func TestPrintSeedCheck(t *testing.T) {
	full := ingest.SeedCheckResult{
		Rows: 10, Duplicates: 2, LatestLedger: 1000,
		Found: 7, NotFound: 2, Archived: 1, HintMismatch: 3,
		Wasm: 4, WasmRef: 2, SAC: 1,
		Invalid: []string{"not-a-contract-id", "also-bad"},
	}

	t.Run("renders every section when there is something in each", func(t *testing.T) {
		var buf bytes.Buffer
		if err := printSeedCheck(&buf, full); err != nil {
			t.Fatalf("printSeedCheck: %v", err)
		}
		out := buf.String()
		for _, want := range []string{
			"rows: 10 unique (2 duplicate); latest_ledger: 1000",
			"found: 7  not_found: 2  archived: 1",
			"hint_mismatch: 3",
			"kinds: wasm: 4  wasm_ref: 2  sac: 1",
			"invalid: not-a-contract-id",
			"invalid: also-bad",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("output is missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("omits the sections that have nothing to report", func(t *testing.T) {
		var buf bytes.Buffer
		empty := ingest.SeedCheckResult{Rows: 3, LatestLedger: 10, NotFound: 3}
		if err := printSeedCheck(&buf, empty); err != nil {
			t.Fatalf("printSeedCheck: %v", err)
		}
		out := buf.String()
		// No hints mismatched and nothing was found, so neither line belongs:
		// printing them as zeros reads as a finding.
		if strings.Contains(out, "hint_mismatch") {
			t.Errorf("hint_mismatch printed with none to report:\n%s", out)
		}
		if strings.Contains(out, "kinds:") {
			t.Errorf("kinds printed with nothing found:\n%s", out)
		}
		if strings.Contains(out, "invalid:") {
			t.Errorf("invalid printed with no invalid rows:\n%s", out)
		}
	})

	// Every Fprintf is checked, so a closed stdout is an error at whichever
	// step reaches it rather than a silently truncated report.
	t.Run("a failing writer is reported at every step", func(t *testing.T) {
		want := errors.New("closed")
		for allow := range 6 {
			w := &flakyWriter{ok: allow, errv: want}
			if err := printSeedCheck(w, full); !errors.Is(err, want) {
				t.Errorf("printSeedCheck after %d successful writes = %v, want the writer's error", allow, err)
			}
		}
	})
}

// printCheck renders `sep47idx check`, the command an operator runs to ask
// whether the index still agrees with the node. "no differences" and a list of
// differences are opposite answers, so both renderings matter.
func TestPrintCheck(t *testing.T) {
	t.Run("agreement reports no differences", func(t *testing.T) {
		var buf bytes.Buffer
		res := ingest.CheckResult{Checked: 20, Sampled: 25, LastLedger: 900, LatestLedger: 1000}
		if err := printCheck(&buf, "testnet", res); err != nil {
			t.Fatalf("printCheck: %v", err)
		}
		out := buf.String()
		if !strings.Contains(out, "testnet: checked 20 of 25 sampled contracts at last_ledger 900 against RPC latest 1000") {
			t.Errorf("header missing or wrong:\n%s", out)
		}
		if !strings.Contains(out, "no differences") {
			t.Errorf("want the no-differences line:\n%s", out)
		}
		// Nothing was skipped, so the skip line must not appear — printing
		// "skipped 0 ... and 0 archived" reads as a finding.
		if strings.Contains(out, "skipped") {
			t.Errorf("skip line printed with nothing skipped:\n%s", out)
		}
	})

	t.Run("differences are listed with both sides and the rpc ledger", func(t *testing.T) {
		var buf bytes.Buffer
		res := ingest.CheckResult{
			Checked: 2, Sampled: 2, LastLedger: 900, LatestLedger: 1000,
			ChangedAfterIndex: 1, Archived: 2,
			Differences: []ingest.Difference{
				{ContractID: "CABC", Field: "wasm_hash", Stored: "aa", RPC: "bb", RPCLedger: 1000},
			},
		}
		if err := printCheck(&buf, "mainnet", res); err != nil {
			t.Fatalf("printCheck: %v", err)
		}
		out := buf.String()
		for _, want := range []string{
			"skipped 1 changed after last_ledger and 2 archived",
			"1 difference(s):",
			`CABC wasm_hash: stored "aa", rpc "bb" (rpc ledger 1000)`,
		} {
			if !strings.Contains(out, want) {
				t.Errorf("output is missing %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, "no differences") {
			t.Errorf("a report with differences claimed none:\n%s", out)
		}
	})

	t.Run("a failing writer is reported at every step", func(t *testing.T) {
		want := errors.New("closed")
		res := ingest.CheckResult{
			Checked: 1, Sampled: 1, ChangedAfterIndex: 1,
			Differences: []ingest.Difference{{ContractID: "C", Field: "f"}},
		}
		for allow := range 4 {
			w := &flakyWriter{ok: allow, errv: want}
			if err := printCheck(w, "testnet", res); !errors.Is(err, want) {
				t.Errorf("printCheck after %d successful writes = %v, want the writer's error", allow, err)
			}
		}
	})
}

// printClaims renders the SEP evidence for one contract. "not run" and a real
// status are different claims about the same contract, so the absent cases
// have to render as absent rather than as a zero verdict.
func TestPrintClaims(t *testing.T) {
	t.Run("no evidence says so", func(t *testing.T) {
		var buf bytes.Buffer
		if err := printClaims(&buf, nil); err != nil {
			t.Fatalf("printClaims: %v", err)
		}
		if !strings.Contains(buf.String(), "No stored SEP evidence.") {
			t.Errorf("output = %q", buf.String())
		}
	})

	t.Run("an unrun tier renders as not run, not as a verdict", func(t *testing.T) {
		var buf bytes.Buffer
		claims := []store.ClaimDetail{{SEP: 41, Declared: true}}
		if err := printClaims(&buf, claims); err != nil {
			t.Fatalf("printClaims: %v", err)
		}
		out := buf.String()
		if !strings.Contains(out, "SEP-41: declared=true, inferred=not run, verified=not run, protocol=false") {
			t.Errorf("output = %q", out)
		}
	})

	t.Run("inferred and verified detail is rendered when present", func(t *testing.T) {
		var buf bytes.Buffer
		matched := "v1.2.3"
		claims := []store.ClaimDetail{{
			SEP:      41,
			Declared: true,
			Protocol: true,
			// Missing/Mismatched are raw JSON that writeMatchEvidence decodes,
			// so a non-no_spec status needs them well formed.
			Inferred: &store.InferredDetail{
				Status: "match", RulesetVersion: "sep41-v1", MatchedVersion: &matched,
				Missing: json.RawMessage(`[]`), Mismatched: json.RawMessage(`[]`),
			},
			Verified: &store.VerificationDetail{Verdict: "pass", Tool: "sorobanx", ToolVersion: "0.1", Stale: true},
		}}
		if err := printClaims(&buf, claims); err != nil {
			t.Fatalf("printClaims: %v", err)
		}
		out := buf.String()
		for _, want := range []string{
			"inferred=match (sep41-v1), implements v1.2.3",
			"verified=pass (sorobanx 0.1; stale=true)",
			"protocol=true",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("output is missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("no_spec explains why the interface was not compared", func(t *testing.T) {
		var buf bytes.Buffer
		claims := []store.ClaimDetail{{
			SEP:      41,
			Inferred: &store.InferredDetail{Status: "no_spec", RulesetVersion: "sep41-v1"},
		}}
		if err := printClaims(&buf, claims); err != nil {
			t.Fatalf("printClaims: %v", err)
		}
		if !strings.Contains(buf.String(), "no spec section") {
			t.Errorf("want the no_spec explanation:\n%s", buf.String())
		}
	})

	t.Run("a failing writer is reported", func(t *testing.T) {
		want := errors.New("closed")
		claims := []store.ClaimDetail{{SEP: 41, Inferred: &store.InferredDetail{Status: "no_spec"}}}
		for allow := range 2 {
			w := &flakyWriter{ok: allow, errv: want}
			if err := printClaims(w, claims); !errors.Is(err, want) {
				t.Errorf("printClaims after %d successful writes = %v, want the writer's error", allow, err)
			}
		}
		if err := printClaims(&flakyWriter{errv: want}, nil); !errors.Is(err, want) {
			t.Errorf("printClaims(nil) on a closed writer = %v, want the error", err)
		}
	})
}
