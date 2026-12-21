package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// The batch-transaction side of the store (#301). These functions are the ones
// ingest calls while applying a ledger: the checkpoint that detects a network
// reset, the protocol marker, and the per-contract reads an apply depends on.
// They were exercised only indirectly through other packages' tests, so this
// package measured them as untested — and this is where a wrong answer
// silently indexes a ledger against the wrong history.

// syncFixture is a writable store holding one wasm contract, one executable
// reference pointing at it, and the Wasm row itself.
func syncFixture(t *testing.T) *Store {
	t.Helper()
	s, _ := openTest(t)
	ctx := context.Background()
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.UpsertWasm(ctx, WasmRow{
		Hash: wasmHash(1), HasMeta: true, HasSpec: true, MetaJSON: "[]",
		ParseStatus: "ok", ParserVersion: "1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.UpsertContract(ctx, ContractRow{
		ID: contractID(1), Kind: "wasm", CurrentWasmHash: wasmHash(1),
		CreatedLedger: 10, UpdatedLedger: 20,
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return s
}

func wasmHash(n byte) string { return fmt.Sprintf("%064x", n) }
func contractID(n byte) string {
	return "C" + strings.ToUpper(fmt.Sprintf("%055x", n))[:55]
}

func TestCheckpointStringAndParseRoundTrip(t *testing.T) {
	c := Checkpoint{Ledger: 4_294_967_295, Hash: wasmHash(0xab)}
	got, err := parseCheckpoint(c.String())
	if err != nil {
		t.Fatalf("parseCheckpoint(%q): %v", c.String(), err)
	}
	if got != c {
		t.Errorf("round trip = %+v, want %+v", got, c)
	}
	if c.String() != "4294967295:"+wasmHash(0xab) {
		t.Errorf("String() = %q", c.String())
	}
}

// parseCheckpoint is the guard against reading a checkpoint this code cannot
// trust. Every rejection matters: a malformed value accepted as a checkpoint
// is a reset this index would not notice.
func TestParseCheckpointRejectsEveryMalformedForm(t *testing.T) {
	tests := []struct {
		name  string
		value string
	}{
		{"empty", ""},
		{"no separator", "100" + wasmHash(1)},
		{"missing hash", "100:"},
		{"missing ledger", ":" + wasmHash(1)},
		{"ledger zero", "0:" + wasmHash(1)},
		{"ledger not a number", "abc:" + wasmHash(1)},
		{"ledger negative", "-1:" + wasmHash(1)},
		{"ledger overflows uint32", "4294967296:" + wasmHash(1)},
		{"hash too short", "100:" + wasmHash(1)[:63]},
		{"hash too long", "100:" + wasmHash(1) + "a"},
		// wasmHash(0xab) ends in hex letters, so upper-casing it actually
		// differs — a digits-only hash would pass this check unchanged.
		{"hash uppercase", "100:" + strings.ToUpper(wasmHash(0xab))},
		{"hash not hex", "100:" + strings.Repeat("z", 64)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseCheckpoint(tt.value)
			if err == nil {
				t.Fatalf("parseCheckpoint(%q) = %+v, want an error", tt.value, got)
			}
			if !errors.Is(err, ErrBadCheckpoint) {
				t.Errorf("error = %v, want it to wrap ErrBadCheckpoint", err)
			}
			if got != (Checkpoint{}) {
				t.Errorf("checkpoint = %+v on error, want the zero value", got)
			}
		})
	}
}

func TestCheckpointPersistsAndReadsBack(t *testing.T) {
	s := syncFixture(t)
	ctx := context.Background()

	// A fresh index has committed no batch, so there is no checkpoint.
	if _, err := s.Checkpoint(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Checkpoint on a fresh index = %v, want ErrNotFound", err)
	}

	want := Checkpoint{Ledger: 1234, Hash: wasmHash(7)}
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.SetCheckpoint(ctx, want); err != nil {
		t.Fatalf("SetCheckpoint: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	got, err := s.Checkpoint(ctx)
	if err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	if got != want {
		t.Errorf("checkpoint = %+v, want %+v", got, want)
	}
}

// SetCheckpoint validates before writing: a checkpoint that could not be read
// back must never reach the table, or the next startup fails on data this
// process wrote.
func TestSetCheckpointRejectsWhatItCouldNotReadBack(t *testing.T) {
	s := syncFixture(t)
	ctx := context.Background()
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, bad := range []Checkpoint{
		{Ledger: 0, Hash: wasmHash(1)},
		{Ledger: 10, Hash: ""},
		{Ledger: 10, Hash: strings.ToUpper(wasmHash(0xab))},
	} {
		if err := tx.SetCheckpoint(ctx, bad); !errors.Is(err, ErrBadCheckpoint) {
			t.Errorf("SetCheckpoint(%+v) = %v, want ErrBadCheckpoint", bad, err)
		}
	}
}

func TestLastProtocolInsideAndOutsideATransaction(t *testing.T) {
	s := syncFixture(t)
	ctx := context.Background()

	// Nothing recorded yet: ok is false and the error is nil, which is how a
	// caller tells "no batch yet" from "the value is broken".
	p, ok, err := s.LastProtocol(ctx)
	if err != nil || ok || p != 0 {
		t.Fatalf("LastProtocol on a fresh index = (%d, %t, %v), want (0, false, nil)", p, ok, err)
	}

	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.SetLastProtocol(ctx, 23); err != nil {
		t.Fatalf("SetLastProtocol: %v", err)
	}
	// Tx.LastProtocol reads the batch's own uncommitted write, which is the
	// reason it exists alongside Store.LastProtocol.
	if p, ok, err := tx.LastProtocol(ctx); err != nil || !ok || p != 23 {
		t.Fatalf("Tx.LastProtocol = (%d, %t, %v), want (23, true, nil)", p, ok, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if p, ok, err := s.LastProtocol(ctx); err != nil || !ok || p != 23 {
		t.Fatalf("Store.LastProtocol = (%d, %t, %v), want (23, true, nil)", p, ok, err)
	}
}

// A protocol value that is not a number is reported rather than silently read
// as zero: protocol 0 would make the indexer take a pre-Soroban code path.
func TestLastProtocolRejectsAGarbledValue(t *testing.T) {
	s := syncFixture(t)
	ctx := context.Background()
	if err := exec(t, s, `INSERT OR REPLACE INTO sync_state (key, value) VALUES (?, ?)`, KeyLastProtocol, "not-a-number"); err != nil {
		t.Fatal(err)
	}
	p, ok, err := s.LastProtocol(ctx)
	if err == nil {
		t.Fatal("LastProtocol over a garbled value = nil error, want one")
	}
	if !strings.Contains(err.Error(), "invalid") {
		t.Errorf("error = %q, want it to name the invalid value", err)
	}
	if ok || p != 0 {
		t.Errorf("(p, ok) = (%d, %t), want (0, false) on error", p, ok)
	}
}

func TestTxContractReadsCurrentStateAndReportsMissing(t *testing.T) {
	s := syncFixture(t)
	ctx := context.Background()
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	got, err := tx.Contract(ctx, contractID(1))
	if err != nil {
		t.Fatalf("Tx.Contract: %v", err)
	}
	if got.ID != contractID(1) || got.Kind != "wasm" || got.CurrentWasmHash != wasmHash(1) {
		t.Errorf("contract = %+v", got)
	}
	if got.CreatedLedger != 10 || got.UpdatedLedger != 20 || got.Archived {
		t.Errorf("ledgers/archived = %d/%d/%t, want 10/20/false", got.CreatedLedger, got.UpdatedLedger, got.Archived)
	}

	if _, err := tx.Contract(ctx, contractID(99)); !errors.Is(err, ErrNotFound) {
		t.Errorf("Tx.Contract for an unknown id = %v, want ErrNotFound", err)
	}
}

// ExecRef's archived behaviour is the point: an archived reference resolves to
// nothing, so a contract pointing at it is not silently treated as still
// running the old code.
func TestTxExecRefHidesArchivedCode(t *testing.T) {
	s := syncFixture(t)
	ctx := context.Background()
	owner, tag := contractID(1), "v1"
	if err := exec(t, s,
		`INSERT INTO exec_refs (owner_contract_id, tag, wasm_hash, archived) VALUES (?, ?, ?, 0)`,
		owner, tag, wasmHash(1)); err != nil {
		t.Fatal(err)
	}

	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	hash, archived, err := tx.ExecRef(ctx, owner, tag)
	if err != nil {
		t.Fatalf("ExecRef: %v", err)
	}
	if hash != wasmHash(1) || archived {
		t.Errorf("live ref = (%q, %t), want the hash and false", hash, archived)
	}

	if _, _, err := tx.ExecRef(ctx, owner, "missing"); !errors.Is(err, ErrNotFound) {
		t.Errorf("ExecRef for an unknown tag = %v, want ErrNotFound", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Archive it and the hash is withheld, with archived reported true.
	if err := exec(t, s, `UPDATE exec_refs SET archived = 1 WHERE owner_contract_id = ? AND tag = ?`, owner, tag); err != nil {
		t.Fatal(err)
	}
	tx2, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx2.Rollback() }()
	hash, archived, err = tx2.ExecRef(ctx, owner, tag)
	if err != nil {
		t.Fatalf("ExecRef after archival: %v", err)
	}
	if hash != "" || !archived {
		t.Errorf("archived ref = (%q, %t), want (\"\", true)", hash, archived)
	}
}

func TestTxReferencingListsAffectedContractsInOrder(t *testing.T) {
	s := syncFixture(t)
	ctx := context.Background()
	owner, tag := contractID(1), "v1"

	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Two referencing contracts, inserted out of order, plus one pointing at
	// a different tag that must not come back.
	for _, n := range []byte{5, 3} {
		if err := tx.UpsertContract(ctx, ContractRow{
			ID: contractID(n), Kind: "wasm_ref", ExecRefOwner: owner, ExecRefTag: tag,
			CreatedLedger: 10, UpdatedLedger: 10,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.UpsertContract(ctx, ContractRow{
		ID: contractID(9), Kind: "wasm_ref", ExecRefOwner: owner, ExecRefTag: "other",
		CreatedLedger: 10, UpdatedLedger: 10,
	}); err != nil {
		t.Fatal(err)
	}

	ids, err := tx.Referencing(ctx, owner, tag)
	if err != nil {
		t.Fatalf("Referencing: %v", err)
	}
	if len(ids) != 2 || ids[0] != contractID(3) || ids[1] != contractID(5) {
		t.Errorf("Referencing = %v, want contracts 3 and 5 in id order", ids)
	}

	none, err := tx.Referencing(ctx, owner, "nothing-here")
	if err != nil {
		t.Fatalf("Referencing for an unused tag: %v", err)
	}
	if len(none) != 0 {
		t.Errorf("Referencing for an unused tag = %v, want none", none)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
}

// SetCodeArchived changes availability without touching parsed data, which is
// what lets an archived contract keep serving its claims.
func TestTxSetCodeArchivedKeepsParsedData(t *testing.T) {
	s := syncFixture(t)
	ctx := context.Background()

	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.SetCodeArchived(ctx, wasmHash(1), true); err != nil {
		t.Fatalf("SetCodeArchived: %v", err)
	}
	got, err := tx.Contract(ctx, contractID(1))
	if err != nil {
		t.Fatal(err)
	}
	if !got.Archived {
		t.Error("contract not marked archived")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// The Wasm row and its parse status survive.
	var status string
	if err := s.DB.QueryRowContext(ctx, `SELECT parse_status FROM wasm WHERE hash = ?`, wasmHash(1)).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "ok" {
		t.Errorf("parse_status = %q, want it untouched", status)
	}

	// And it reverses.
	tx2, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx2.SetCodeArchived(ctx, wasmHash(1), false); err != nil {
		t.Fatalf("SetCodeArchived(false): %v", err)
	}
	if err := tx2.Commit(); err != nil {
		t.Fatal(err)
	}
	tx3, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx3.Rollback() }()
	if got, err := tx3.Contract(ctx, contractID(1)); err != nil || got.Archived {
		t.Errorf("contract = (%+v, %v), want archived false", got, err)
	}
}

// WasmArchived distinguishes "never available for parsing" from "not indexed
// yet", which decides whether a fetch is worth retrying.
func TestTxWasmArchivedReportsOnlyArchivedCode(t *testing.T) {
	s := syncFixture(t)
	ctx := context.Background()
	if err := exec(t, s,
		`INSERT INTO wasm (hash, has_meta, has_spec, meta_json, parse_status, parser_version) VALUES (?, 0, 0, '[]', 'archived', '1')`,
		wasmHash(2)); err != nil {
		t.Fatal(err)
	}

	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	for _, tt := range []struct {
		name string
		hash string
		want bool
	}{
		{"parsed code is not archived", wasmHash(1), false},
		{"archived code is", wasmHash(2), true},
		// An unknown hash is not archived: it has simply not been seen, and
		// reporting it as archived would stop the fetcher retrying it.
		{"an unknown hash is not archived", wasmHash(3), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tx.WasmArchived(ctx, tt.hash)
			if err != nil {
				t.Fatalf("WasmArchived: %v", err)
			}
			if got != tt.want {
				t.Errorf("WasmArchived(%s) = %t, want %t", tt.hash[:8], got, tt.want)
			}
		})
	}
}
