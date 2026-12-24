package main

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/store"
	"github.com/stellar/go-stellar-sdk/strkey"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
)

func doctorRPC(t *testing.T, passphrase string, latest uint32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		var result any
		switch req.Method {
		case "getNetwork":
			result = map[string]any{"passphrase": passphrase, "protocolVersion": 29}
		case "getLatestLedger":
			result = map[string]any{"sequence": latest}
		default:
			t.Errorf("unexpected method %s", req.Method)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func doctorReportOf(t *testing.T, out []byte) doctorReport {
	t.Helper()
	var r doctorReport
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	return r
}

func doctorCheckStatus(r doctorReport, name string) string {
	for _, c := range r.Checks {
		if c.Name == name {
			return c.Status
		}
	}
	return "<missing>"
}

func TestDoctorPassesHealthyIndex(t *testing.T) {
	db, _, _ := readFixture(t)
	srv := doctorRPC(t, config.Testnet.Passphrase, 12)
	t.Setenv("SEP47IDX_DB", db)
	t.Setenv("SEP47IDX_RPC_URL", srv.URL)

	var out, errb bytes.Buffer
	if code := run([]string{"doctor", "--json"}, &out, &errb); code != exitOK {
		t.Fatalf("code = %d, stderr = %s, out = %s", code, errb.String(), out.String())
	}
	r := doctorReportOf(t, out.Bytes())
	if !r.OK || len(r.Checks) != 12 {
		t.Fatalf("report = %+v", r)
	}
	for _, c := range r.Checks {
		if c.Status != doctorPass || c.Detail == "" {
			t.Fatalf("check %s = %s: %s", c.Name, c.Status, c.Detail)
		}
	}
}

func doctorInconsistencyFixture(t *testing.T) (string, *store.Store) {
	t.Helper()
	db := filepath.Join(t.TempDir(), "inconsistent.db")
	ctx := context.Background()
	s, err := store.Open(ctx, db, store.Options{Passphrase: config.Testnet.Passphrase})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return db, s
}

// execRaw runs raw SQL inside the transaction, bypassing Go helpers, to
// build an inconsistent state directly in SQL (§5.8).
func execRaw(t *testing.T, tx *store.Tx, q string, args ...any) {
	t.Helper()
	if err := tx.Exec(context.Background(), q, args...); err != nil {
		t.Fatalf("raw SQL %q: %v", q, err)
	}
}

func TestDoctorReportsCrossTableInconsistencies(t *testing.T) {
	db, s := doctorInconsistencyFixture(t)
	id, err := strkey.Encode(strkey.VersionByteContract, make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("a", 64)
	other := strings.Repeat("b", 64)
	ctx := context.Background()

	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Contract whose current_wasm_hash has no wasm row.
	if err := tx.UpsertContract(ctx, store.ContractRow{ID: id, Kind: "wasm", CurrentWasmHash: hash}); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if _, err := tx.SetVersion(ctx, store.Version{ContractID: id, WasmHash: hash, FromLedger: 10}); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	// Claim for an unknown wasm hash.
	if err := tx.ReplaceClaims(ctx, other, "sep47-meta", []store.ClaimRow{{SEP: 41, RawToken: "41"}}); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	// Match under a ruleset that is not loaded.
	if err := tx.UpsertMatch(ctx, store.MatchRow{Hash: other, SEP: 99, RulesetVersion: "sep99-v9.9.9", Status: "match",
		OKCount: 0, MissingJSON: "[]", MismatchedJSON: "[]", MatchedVariantsJSON: "{}", ComputedAt: "2026-01-01T00:00:00Z"}); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	// wasm_ref contract whose reference is not in exec_refs.
	var ownerRaw [32]byte
	ownerRaw[0] = 90
	owner, err := strkey.Encode(strkey.VersionByteContract, ownerRaw[:])
	if err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.UpsertContract(ctx, store.ContractRow{ID: owner, Kind: "wasm_ref", ExecRefOwner: owner, ExecRefTag: "v99"}); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if _, err := tx.SetVersion(ctx, store.Version{ContractID: owner, ExecRefOwner: owner, ExecRefTag: "v99", FromLedger: 10}); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	// Overlapping version ranges for a second contract, built with raw SQL
	// to bypass the trigger that prevents two current (to_ledger IS NULL) rows.
	var id2Raw [32]byte
	id2Raw[0] = 42
	id2, err := strkey.Encode(strkey.VersionByteContract, id2Raw[:])
	if err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	execRaw(t, tx, `INSERT INTO contract_versions (contract_id, wasm_hash, from_ledger, to_ledger)
		VALUES (?, ?, 10, 20)`, id2, hash)
	execRaw(t, tx, `INSERT INTO contract_versions (contract_id, wasm_hash, from_ledger, to_ledger)
		VALUES (?, ?, 15, 25)`, id2, other)

	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	t.Setenv("SEP47IDX_DB", db)

	// Build a minimal RPC server so the RPC check passes.
	srv := doctorRPC(t, config.Testnet.Passphrase, 100)
	t.Setenv("SEP47IDX_RPC_URL", srv.URL)

	var out, errb bytes.Buffer
	if code := run([]string{"doctor", "--json"}, &out, &errb); code != exitError {
		t.Fatalf("code = %d, want %d; stderr = %s, out = %s", code, exitError, errb.String(), out.String())
	}
	r := doctorReportOf(t, out.Bytes())
	if r.OK {
		t.Fatalf("expected report not OK, got %+v", r)
	}
	wantFail := map[string]bool{
		"contracts-without-wasm":       true,
		"claims-for-unknown-hashes":    true,
		"matches-with-unknown-ruleset": true,
		"wasm-refs-without-exec-ref":   true,
		"overlapping-version-ranges":   true,
	}
	for _, c := range r.Checks {
		if wantFail[c.Name] {
			if c.Status != doctorFail || c.Count != 1 {
				t.Fatalf("check %s = %s count=%d detail=%q, want fail count=1", c.Name, c.Status, c.Count, c.Detail)
			}
		}
	}
}

func TestDoctorConsistencyChecksAreReadOnly(t *testing.T) {
	db, _, _ := readFixture(t)
	srv := doctorRPC(t, config.Testnet.Passphrase, 12)
	t.Setenv("SEP47IDX_DB", db)
	t.Setenv("SEP47IDX_RPC_URL", srv.URL)

	before, err := os.ReadFile(db) // #nosec G304 -- test-owned temp database
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(before)
	if code := run([]string{"doctor", "--json"}, &bytes.Buffer{}, &bytes.Buffer{}); code != exitOK {
		t.Fatalf("code = %d", code)
	}
	after, err := os.ReadFile(db) // #nosec G304 -- test-owned temp database
	if err != nil {
		t.Fatal(err)
	}
	if got := sha256.Sum256(after); got != sum {
		t.Fatalf("doctor changed the database: %s != %s", hex.EncodeToString(got[:]), hex.EncodeToString(sum[:]))
	}
}

func TestDoctorReportsMissingDatabase(t *testing.T) {
	srv := doctorRPC(t, config.Testnet.Passphrase, 12)
	t.Setenv("SEP47IDX_DB", t.TempDir()+"/absent.db")
	t.Setenv("SEP47IDX_RPC_URL", srv.URL)

	var out, errb bytes.Buffer
	if code := run([]string{"doctor", "--json"}, &out, &errb); code != exitError {
		t.Fatalf("code = %d, want %d; out = %s", code, exitError, out.String())
	}
	r := doctorReportOf(t, out.Bytes())
	if r.OK || doctorCheckStatus(r, "database") != doctorFail {
		t.Fatalf("report = %+v", r)
	}
	if doctorCheckStatus(r, "rpc") != doctorPass {
		t.Fatalf("RPC should still be checked and pass: %+v", r)
	}
	if doctorCheckStatus(r, "sync_state") != "<missing>" {
		t.Fatalf("sync_state should be skipped when the database did not open: %+v", r)
	}
	if !strings.Contains(out.String(), "sep47idx sync") {
		t.Fatalf("missing fix suggestion: %s", out.String())
	}
}

func TestDoctorReportsWrongNetwork(t *testing.T) {
	db, _, _ := readFixture(t) // records the testnet passphrase
	srv := doctorRPC(t, config.Mainnet.Passphrase, 12)
	t.Setenv("SEP47IDX_DB", db)
	t.Setenv("SEP47IDX_NETWORK", "mainnet")
	t.Setenv("SEP47IDX_RPC_URL", srv.URL)

	var out, errb bytes.Buffer
	if code := run([]string{"doctor", "--json"}, &out, &errb); code != exitError {
		t.Fatalf("code = %d, out = %s", code, out.String())
	}
	r := doctorReportOf(t, out.Bytes())
	if doctorCheckStatus(r, "database") != doctorFail || !strings.Contains(out.String(), "matching --network") {
		t.Fatalf("report = %+v", r)
	}
}

func TestDoctorReportsWrongRPCNetwork(t *testing.T) {
	db, _, _ := readFixture(t)
	srv := doctorRPC(t, config.Mainnet.Passphrase, 12)
	t.Setenv("SEP47IDX_DB", db)
	t.Setenv("SEP47IDX_RPC_URL", srv.URL)

	var out, errb bytes.Buffer
	if code := run([]string{"doctor", "--json"}, &out, &errb); code != exitError {
		t.Fatalf("code = %d, out = %s", code, out.String())
	}
	r := doctorReportOf(t, out.Bytes())
	if doctorCheckStatus(r, "rpc") != doctorFail || !strings.Contains(out.String(), "point --rpc-url") {
		t.Fatalf("report = %+v", r)
	}
	if doctorCheckStatus(r, "lag") != doctorSkip {
		t.Fatalf("lag should be skipped without a tip: %+v", r)
	}
}

func TestDoctorReportsUnreachableRPC(t *testing.T) {
	db, _, _ := readFixture(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	t.Setenv("SEP47IDX_DB", db)
	t.Setenv("SEP47IDX_RPC_URL", url)

	var out, errb bytes.Buffer
	if code := run([]string{"doctor", "--json"}, &out, &errb); code != exitError {
		t.Fatalf("code = %d, out = %s", code, out.String())
	}
	r := doctorReportOf(t, out.Bytes())
	if doctorCheckStatus(r, "rpc") != doctorFail {
		t.Fatalf("report = %+v", r)
	}
}

func TestDoctorReportsDiskAndLagThresholds(t *testing.T) {
	db, _, _ := readFixture(t)
	srv := doctorRPC(t, config.Testnet.Passphrase, 1000)
	t.Setenv("SEP47IDX_DB", db)
	t.Setenv("SEP47IDX_RPC_URL", srv.URL)

	var out, errb bytes.Buffer
	if code := run([]string{"doctor", "--json", "--min-free-mb", "999999999", "--max-lag", "5"}, &out, &errb); code != exitError {
		t.Fatalf("code = %d, out = %s", code, out.String())
	}
	r := doctorReportOf(t, out.Bytes())
	for _, name := range []string{"disk", "lag"} {
		if doctorCheckStatus(r, name) != doctorFail {
			t.Fatalf("%s should fail: %+v", name, r)
		}
	}
	if !strings.Contains(out.String(), "free space") || !strings.Contains(out.String(), "follow process") {
		t.Fatalf("missing fixes: %s", out.String())
	}
}

func TestDoctorDoesNotWriteDatabase(t *testing.T) {
	db, _, _ := readFixture(t)
	srv := doctorRPC(t, config.Testnet.Passphrase, 12)
	t.Setenv("SEP47IDX_DB", db)
	t.Setenv("SEP47IDX_RPC_URL", srv.URL)

	before, err := os.ReadFile(db) // #nosec G304 -- test-owned temp database
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(before)
	if code := run([]string{"doctor", "--json"}, &bytes.Buffer{}, &bytes.Buffer{}); code != exitOK {
		t.Fatalf("code = %d", code)
	}
	after, err := os.ReadFile(db) // #nosec G304 -- test-owned temp database
	if err != nil {
		t.Fatal(err)
	}
	if got := sha256.Sum256(after); got != sum {
		t.Fatalf("doctor changed the database: %s != %s", hex.EncodeToString(got[:]), hex.EncodeToString(sum[:]))
	}
}

func TestDoctorRejectsArguments(t *testing.T) {
	t.Setenv("SEP47IDX_DB", t.TempDir()+"/absent.db")
	var out, errb bytes.Buffer
	if code := run([]string{"doctor", "extra"}, &out, &errb); code != exitError {
		t.Fatalf("code = %d", code)
	}
}
func TestDoctorStallCheck(t *testing.T) {
	ctx := context.Background()
	// Test stalled state (commit is old, RPC tip is ahead)
	dir1 := t.TempDir()
	dbPath1 := filepath.Join(dir1, "test.db")
	s1, err := store.Open(ctx, dbPath1, store.Options{Passphrase: config.Testnet.Passphrase})
	if err != nil {
		t.Fatal(err)
	}
	tx1, err := s1.Begin(ctx)
	if err != nil {
		_ = s1.Close() // the test is failing already; this only releases the file
		t.Fatal(err)
	}
	if err := tx1.SetState(ctx, store.KeyLastLedger, "100"); err != nil {
		_ = tx1.Rollback() // the test is failing already
		_ = s1.Close()     // the test is failing already; this only releases the file
		t.Fatal(err)
	}
	if err := tx1.SetCheckpoint(ctx, store.Checkpoint{Ledger: 100, Hash: strings.Repeat("0", 64)}); err != nil {
		_ = tx1.Rollback() // the test is failing already
		_ = s1.Close()     // the test is failing already; this only releases the file
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-3 * time.Minute).Unix()
	if err := tx1.SetLastCommitTime(ctx, oldTime); err != nil {
		_ = tx1.Rollback() // the test is failing already
		_ = s1.Close()     // the test is failing already; this only releases the file
		t.Fatal(err)
	}
	if err := tx1.Commit(); err != nil {
		_ = s1.Close() // the test is failing already; this only releases the file
		t.Fatal(err)
	}
	_ = s1.Close() // the test is failing already; this only releases the file

	srv1 := doctorRPC(t, config.Testnet.Passphrase, 105)
	t.Setenv("SEP47IDX_DB", dbPath1)
	t.Setenv("SEP47IDX_RPC_URL", srv1.URL)

	var out1, errb1 bytes.Buffer
	if code := run([]string{"doctor", "--json"}, &out1, &errb1); code != exitError {
		t.Fatalf("stalled doctor expected exitError, got code=%d out=%s", code, out1.String())
	}
	r1 := doctorReportOf(t, out1.Bytes())
	if doctorCheckStatus(r1, "stall") != doctorFail {
		t.Fatalf("expected stall check to fail, got report: %+v", r1)
	}

	// Test non-stalled state (commit is recent)
	dir2 := t.TempDir()
	dbPath2 := filepath.Join(dir2, "test.db")
	s2, err := store.Open(ctx, dbPath2, store.Options{Passphrase: config.Testnet.Passphrase})
	if err != nil {
		t.Fatal(err)
	}
	tx2, err := s2.Begin(ctx)
	if err != nil {
		_ = s2.Close() // the test is failing already; this only releases the file
		t.Fatal(err)
	}
	if err := tx2.SetState(ctx, store.KeyLastLedger, "100"); err != nil {
		_ = tx2.Rollback() // the test is failing already
		_ = s2.Close()     // the test is failing already; this only releases the file
		t.Fatal(err)
	}
	if err := tx2.SetCheckpoint(ctx, store.Checkpoint{Ledger: 100, Hash: strings.Repeat("0", 64)}); err != nil {
		_ = tx2.Rollback() // the test is failing already
		_ = s2.Close()     // the test is failing already; this only releases the file
		t.Fatal(err)
	}
	recentTime := time.Now().Unix()
	if err := tx2.SetLastCommitTime(ctx, recentTime); err != nil {
		_ = tx2.Rollback() // the test is failing already
		_ = s2.Close()     // the test is failing already; this only releases the file
		t.Fatal(err)
	}
	if err := tx2.Commit(); err != nil {
		_ = s2.Close() // the test is failing already; this only releases the file
		t.Fatal(err)
	}
	_ = s2.Close() // the test is failing already; this only releases the file

	srv2 := doctorRPC(t, config.Testnet.Passphrase, 105)
	t.Setenv("SEP47IDX_DB", dbPath2)
	t.Setenv("SEP47IDX_RPC_URL", srv2.URL)

	var out2, errb2 bytes.Buffer
	if code := run([]string{"doctor", "--json"}, &out2, &errb2); code != exitOK {
		t.Fatalf("non-stalled doctor expected exitOK, got code=%d stderr=%s out=%s", code, errb2.String(), out2.String())
	}
	r2 := doctorReportOf(t, out2.Bytes())
	if doctorCheckStatus(r2, "stall") != doctorPass {
		t.Fatalf("expected stall check to pass, got report: %+v", r2)
	}
}
