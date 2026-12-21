package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/store"
	"github.com/stellar/go-stellar-sdk/strkey"
)

func TestContractCLIPositionalFlagsAndNotFound(t *testing.T) {
	db, id, _ := readFixture(t)
	t.Setenv("SEP47IDX_DB", db)
	for _, args := range [][]string{{"contract", id, "--json"}, {"contract", "--json", id}} {
		var out, errb bytes.Buffer
		if code := run(args, &out, &errb); code != 0 {
			t.Fatal(code, errb.String())
		}
		var d store.ContractDetail
		if err := json.Unmarshal(out.Bytes(), &d); err != nil || d.ContractID != id || !d.Claims[0].Declared {
			t.Fatal(out.String())
		}
	}
	var out, errb bytes.Buffer
	if code := run([]string{"contract", id, "--history", "--json"}, &out, &errb); code != 0 {
		t.Fatal(code, errb.String())
	}
	var h store.HistoryDetail
	if err := json.Unmarshal(out.Bytes(), &h); err != nil || len(h.History) != 1 || h.History[0].FromLedger != 10 {
		t.Fatal(out.String())
	}
	b := make([]byte, 32)
	b[0] = 1
	missing, err := strkey.Encode(strkey.VersionByteContract, b)
	if err != nil {
		t.Fatal(err)
	}
	if code := run([]string{"contract", missing}, &bytes.Buffer{}, &bytes.Buffer{}); code != 2 {
		t.Fatal(code)
	}
	for _, args := range [][]string{{"contract", "invalid"}, {"contract"}, {"contract", id, "extra"}} {
		if code := run(args, &bytes.Buffer{}, &bytes.Buffer{}); code != 1 {
			t.Fatal(args, code)
		}
	}
}

// inferredFixture creates a database with a contract that has an interface
// match row so that printClaims can show the evidence.
func inferredFixture(t *testing.T, status, missingJSON, mismatchedJSON string) (dbPath, contractID string) {
	t.Helper()
	db := filepath.Join(t.TempDir(), "inferred.db")
	ctx := context.Background()
	s, err := store.Open(ctx, db, store.Options{Passphrase: config.Testnet.Passphrase})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	id, err := strkey.Encode(strkey.VersionByteContract, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("b", 64)
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.UpsertWasm(ctx, store.WasmRow{Hash: hash, MetaJSON: "[]", ParseStatus: "ok", ParserVersion: "1"}); err != nil {
		t.Fatal(err)
	}
	if err = tx.UpsertContract(ctx, store.ContractRow{ID: id, Kind: "wasm", CurrentWasmHash: hash}); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.SetVersion(ctx, store.Version{ContractID: id, WasmHash: hash, FromLedger: 10}); err != nil {
		t.Fatal(err)
	}
	if err = tx.ReplaceClaims(ctx, hash, "sep47-meta", []store.ClaimRow{{SEP: 41, RawToken: "41"}}); err != nil {
		t.Fatal(err)
	}
	if err = tx.UpsertMatch(ctx, store.MatchRow{
		Hash: hash, SEP: 41, RulesetVersion: "sep41-v0.5.2",
		Status: status, OKCount: 8,
		MissingJSON:         missingJSON,
		MismatchedJSON:      mismatchedJSON,
		MatchedVariantsJSON: "{}",
		ComputedAt:          time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	if err = tx.SetLastLedger(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return db, id
}

func TestContractCLIInferredEvidence(t *testing.T) {
	missingJSON := `["burn","burn_from"]`
	mismatchedJSON := `[{"fn":"transfer","expected":{"inputs":["Address","MuxedAddress","i128"],"outputs":[]},"actual":{"inputs":["Address","Address","i128"],"outputs":[]},"optional":false,"reason":""}]`
	db, id := inferredFixture(t, "partial", missingJSON, mismatchedJSON)
	t.Setenv("SEP47IDX_DB", db)
	var out, errb bytes.Buffer
	if code := run([]string{"contract", id}, &out, &errb); code != 0 {
		t.Fatal(code, errb.String())
	}
	got := out.String()
	if !strings.Contains(got, "Missing: burn, burn_from") {
		t.Errorf("missing evidence line not found in output:\n%s", got)
	}
	if !strings.Contains(got, "Mismatched transfer") {
		t.Errorf("mismatched evidence line not found in output:\n%s", got)
	}
}

func TestContractCLINoSpecEvidence(t *testing.T) {
	db, id := inferredFixture(t, "no_spec", `[]`, `[]`)
	t.Setenv("SEP47IDX_DB", db)
	var out, errb bytes.Buffer
	if code := run([]string{"contract", id}, &out, &errb); code != 0 {
		t.Fatal(code, errb.String())
	}
	got := out.String()
	if !strings.Contains(got, "no spec section") {
		t.Errorf("no_spec note not found in output:\n%s", got)
	}
}

func TestContractCLIMatchEvidence(t *testing.T) {
	db, id := inferredFixture(t, "match", `[]`, `[]`)
	t.Setenv("SEP47IDX_DB", db)
	var out, errb bytes.Buffer
	if code := run([]string{"contract", id}, &out, &errb); code != 0 {
		t.Fatal(code, errb.String())
	}
	got := out.String()
		if strings.Contains(got, "Missing:") || strings.Contains(got, "Mismatched") {
			t.Errorf("unexpected evidence lines for match status:\n%s", got)
		}
}

func TestContractHistoryChangesUpgradeFullToPartial(t *testing.T) {
	db := filepath.Join(t.TempDir(), "upgrade.db")
	ctx := context.Background()
	s, err := store.Open(ctx, db, store.Options{Passphrase: config.Testnet.Passphrase})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()

	id, err := strkey.Encode(strkey.VersionByteContract, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	fullHash := strings.Repeat("a", 64)
	partialHash := strings.Repeat("b", 64)

	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Version 1: token_full_sep, declares and matches SEP-41.
	if err := tx.UpsertWasm(ctx, store.WasmRow{Hash: fullHash, ParseStatus: "ok", ParserVersion: "1"}); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.UpsertContract(ctx, store.ContractRow{ID: id, Kind: "wasm", CurrentWasmHash: fullHash}); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if _, err := tx.SetVersion(ctx, store.Version{ContractID: id, WasmHash: fullHash, FromLedger: 10}); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.ReplaceClaims(ctx, fullHash, "sep47-meta", []store.ClaimRow{{SEP: 41, RawToken: "41"}}); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.UpsertMatch(ctx, store.MatchRow{
		Hash:             fullHash,
		SEP:              41,
		RulesetVersion:   "sep41-v0.5.2",
		Status:           "match",
		OKCount:          10,
		MissingJSON:      "[]",
		MismatchedJSON:   "[]",
		MatchedVariantsJSON: "{}",
		ComputedAt:       "2026-10-07T00:00:00Z",
	}); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	// Version 2: token_partial, still declares SEP-41 but infers only partial
	// (missing burn and burn_from).
	if err := tx.UpsertWasm(ctx, store.WasmRow{Hash: partialHash, ParseStatus: "ok", ParserVersion: "1"}); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.UpsertContract(ctx, store.ContractRow{ID: id, Kind: "wasm", CurrentWasmHash: partialHash, UpdatedLedger: 20}); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if _, err := tx.SetVersion(ctx, store.Version{ContractID: id, WasmHash: partialHash, FromLedger: 20}); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.ReplaceClaims(ctx, partialHash, "sep47-meta", []store.ClaimRow{{SEP: 41, RawToken: "41"}}); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.UpsertMatch(ctx, store.MatchRow{
		Hash:             partialHash,
		SEP:              41,
		RulesetVersion:   "sep41-v0.5.2",
		Status:           "partial",
		OKCount:          8,
		MissingJSON:      `["burn","burn_from"]`,
		MismatchedJSON:   "[]",
		MatchedVariantsJSON: "{}",
		ComputedAt:       "2026-10-07T00:00:00Z",
	}); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.SetLastLedger(ctx, 20); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	t.Setenv("SEP47IDX_DB", db)

	var out, errb bytes.Buffer
	if code := run([]string{"contract", id, "--history", "--json"}, &out, &errb); code != 0 {
		t.Fatal(code, errb.String())
	}
	var h store.HistoryDetail
	if err := json.Unmarshal(out.Bytes(), &h); err != nil {
		t.Fatalf("json: %v\n%s", err, out.String())
	}
	if len(h.History) != 2 {
		t.Fatalf("expected 2 versions, got %d", len(h.History))
	}
	// First version: nothing to compare against.
	if h.History[0].Changes != nil {
		t.Fatalf("first version should have nil changes, got %+v", h.History[0].Changes)
	}
	// Second version: inferred changed from match to partial.
	ch := h.History[1].Changes
	if ch == nil {
		t.Fatal("second version should have changes")
	}
	if ch.Inferred == nil {
		t.Fatalf("expected inferred changes, got %+v", ch)
	}
	if !slicesEqual(ch.Inferred.Gained, []int{41}) {
		t.Fatalf("inferred gained = %v, want [41]", ch.Inferred.Gained)
	}
	if !slicesEqual(ch.Inferred.Lost, []int{41}) {
		t.Fatalf("inferred lost = %v, want [41]", ch.Inferred.Lost)
	}
	if ch.Declared != nil {
		t.Fatalf("declared should be unchanged (SEP-41 still declared), got %+v", ch.Declared)
	}
}

func slicesEqual(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// lifetimeFixture indexes one contract; with is true it records a TTL and the
// provenance of its current version.
func lifetimeFixture(t *testing.T, with bool) (string, string) {
	t.Helper()
	db := filepath.Join(t.TempDir(), "testnet.db")
	ctx := context.Background()
	s, err := store.Open(ctx, db, store.Options{Passphrase: config.Testnet.Passphrase})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	id, err := strkey.Encode(strkey.VersionByteContract, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("c", 64)
	row := store.ContractRow{ID: id, Kind: "wasm", CurrentWasmHash: hash}
	ver := store.Version{ContractID: id, WasmHash: hash, FromLedger: 10}
	if with {
		live := uint32(123456)
		row.LiveUntilLedger = &live
		ver.CreatedTxHash = strings.Repeat("d", 64)
		ver.CreatedSourceAccount = "GAAZI4TCR3TY5OJHCTJC2A4QSY6CJWJH5IAJTGKIN2ER7LBNVKOCCWN7"
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.UpsertWasm(ctx, store.WasmRow{Hash: hash, MetaJSON: "[]", ParseStatus: "ok", ParserVersion: "1"}); err != nil {
		t.Fatal(err)
	}
	if err = tx.UpsertContract(ctx, row); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.SetVersion(ctx, ver); err != nil {
		t.Fatal(err)
	}
	if err = tx.SetLastLedger(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return db, id
}

func TestContractCLITTLAndProvenance(t *testing.T) {
	t.Run("recorded values appear in human and JSON output", func(t *testing.T) {
		db, id := lifetimeFixture(t, true)
		t.Setenv("SEP47IDX_DB", db)
		var out, errb bytes.Buffer
		if code := run([]string{"contract", id}, &out, &errb); code != 0 {
			t.Fatal(code, errb.String())
		}
		for _, want := range []string{
			"Live until ledger: 123456\n",
			"Created by transaction: " + strings.Repeat("d", 64) + "\n",
			"Created by source account: GAAZI4TCR3TY5OJHCTJC2A4QSY6CJWJH5IAJTGKIN2ER7LBNVKOCCWN7\n",
		} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("human output lacks %q:\n%s", want, out.String())
			}
		}
		out.Reset()
		if code := run([]string{"contract", id, "--json"}, &out, &errb); code != 0 {
			t.Fatal(code, errb.String())
		}
		var got contractOutput
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if got.LiveUntilLedger == nil || *got.LiveUntilLedger != 123456 || got.CreatedTxHash == nil || *got.CreatedTxHash != strings.Repeat("d", 64) ||
			got.CreatedSourceAccount == nil || *got.CreatedSourceAccount != "GAAZI4TCR3TY5OJHCTJC2A4QSY6CJWJH5IAJTGKIN2ER7LBNVKOCCWN7" {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("unknown values print unknown and are null in JSON", func(t *testing.T) {
		db, id := lifetimeFixture(t, false)
		t.Setenv("SEP47IDX_DB", db)
		var out, errb bytes.Buffer
		if code := run([]string{"contract", id}, &out, &errb); code != 0 {
			t.Fatal(code, errb.String())
		}
		for _, want := range []string{"Live until ledger: unknown (TTL not observed)\n", "Created by transaction: unknown\n", "Created by source account: unknown\n"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("human output lacks %q:\n%s", want, out.String())
			}
		}
		out.Reset()
		if code := run([]string{"contract", id, "--json"}, &out, &errb); code != 0 {
			t.Fatal(code, errb.String())
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(out.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"live_until_ledger", "created_tx_hash", "created_source_account"} {
			if v, ok := raw[key]; !ok || string(v) != "null" {
				t.Errorf("%s = %s (present %t), want null", key, v, ok)
			}
		}
	})
}
