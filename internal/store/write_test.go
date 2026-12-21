package store

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// inTx runs f in a committed transaction.
func inTx(t *testing.T, s *Store, f func(*Tx) error) {
	t.Helper()
	tx, err := s.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := f(tx); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func queryString(t *testing.T, s *Store, q string, args ...any) string {
	t.Helper()
	var v *string
	if err := s.DB.QueryRow(q, args...).Scan(&v); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	if v == nil {
		return "<nil>"
	}
	return *v
}

func TestUpsertWasmArchivedKeepsLastKnownData(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	inTx(t, s, func(tx *Tx) error {
		return tx.UpsertWasm(ctx, WasmRow{Hash: "aa", SizeBytes: 100, FirstSeenLedger: 50, HasMeta: true, HasSpec: true,
			SEPEntryCount: 1, MetaJSON: `[{"key":"sep","value":"41"}]`, ParseStatus: "ok", ParserVersion: "1"})
	})
	inTx(t, s, func(tx *Tx) error {
		return tx.UpsertWasm(ctx, WasmRow{Hash: "aa", FirstSeenLedger: 40, ParseStatus: "archived", ParserVersion: "1"})
	})
	got := queryString(t, s, `SELECT parse_status || '|' || size_bytes || '|' || has_meta || '|' || meta_json || '|' || first_seen_ledger FROM wasm WHERE hash = 'aa'`)
	if got != `ok|100|1|[{"key":"sep","value":"41"}]|40` {
		t.Fatalf("row = %s; archival must keep parsed data, and first_seen keeps the earliest", got)
	}
	inTx(t, s, func(tx *Tx) error {
		return tx.UpsertWasm(ctx, WasmRow{Hash: "bb", ParseStatus: "archived", ParserVersion: "1"})
	})
	if got := queryString(t, s, `SELECT parse_status FROM wasm WHERE hash = 'bb'`); got != "archived" {
		t.Fatalf("never-parsed archived wasm = %s", got)
	}
}

func TestReplaceClaims(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	inTx(t, s, func(tx *Tx) error {
		return tx.ReplaceClaims(ctx, "aa", "sep47-meta", []ClaimRow{{SEP: 41, RawToken: "41"}, {SEP: 40, RawToken: "040", Anomaly: "leading_zero"}})
	})
	inTx(t, s, func(tx *Tx) error { // replay: no change
		return tx.ReplaceClaims(ctx, "aa", "sep47-meta", []ClaimRow{{SEP: 41, RawToken: "41"}, {SEP: 40, RawToken: "040", Anomaly: "leading_zero"}})
	})
	if got := queryString(t, s, `SELECT group_concat(sep || ':' || raw_token || ':' || COALESCE(anomaly,''), ',') FROM (SELECT * FROM wasm_claims ORDER BY sep)`); got != "40:040:leading_zero,41:41:" {
		t.Fatalf("claims = %s", got)
	}
	inTx(t, s, func(tx *Tx) error { // a re-parse that no longer yields 40 removes it
		return tx.ReplaceClaims(ctx, "aa", "sep47-meta", []ClaimRow{{SEP: 41, RawToken: "41"}})
	})
	if got := queryString(t, s, `SELECT group_concat(sep) FROM wasm_claims`); got != "41" {
		t.Fatalf("claims = %s", got)
	}
	inTx(t, s, func(tx *Tx) error { return tx.ReplaceClaims(ctx, "aa", "other-source", nil) })
	if got := queryString(t, s, `SELECT group_concat(sep) FROM wasm_claims`); got != "41" {
		t.Fatalf("another source's empty set touched sep47-meta claims: %s", got)
	}
}

func TestSetVersion(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	set := func(v Version) bool {
		var changed bool
		inTx(t, s, func(tx *Tx) error {
			var err error
			changed, err = tx.SetVersion(ctx, v)
			return err
		})
		return changed
	}
	rows := func() string {
		return queryString(t, s, `SELECT group_concat(r, ' ') FROM (SELECT COALESCE(wasm_hash,'-') || '@' || from_ledger || '-' || COALESCE(to_ledger,'') AS r
			FROM contract_versions WHERE contract_id = 'C1' ORDER BY from_ledger)`)
	}
	if !set(Version{ContractID: "C1", WasmHash: "aa", FromLedger: 10}) || rows() != "aa@10-" {
		t.Fatalf("first version: %s", rows())
	}
	if set(Version{ContractID: "C1", WasmHash: "aa", FromLedger: 15}) || rows() != "aa@10-" {
		t.Fatalf("same code again must not open a version: %s", rows())
	}
	if !set(Version{ContractID: "C1", WasmHash: "bb", FromLedger: 20}) || rows() != "aa@10-20 bb@20-" {
		t.Fatalf("upgrade must close the old row and open one: %s", rows())
	}
	if set(Version{ContractID: "C1", WasmHash: "bb", FromLedger: 20}) || rows() != "aa@10-20 bb@20-" {
		t.Fatalf("replaying the upgrade ledger must change nothing: %s", rows())
	}
	if set(Version{ContractID: "C1", WasmHash: "aa", FromLedger: 12}) || rows() != "aa@10-20 bb@20-" {
		t.Fatalf("replaying an older ledger must not regress history: %s", rows())
	}
	if !set(Version{ContractID: "C1", ExecRefOwner: "C9", ExecRefTag: "v1", WasmHash: "bb", FromLedger: 30}) ||
		rows() != "aa@10-20 bb@20-30 bb@30-" {
		t.Fatalf("switching to a reference with the same hash still records the switch: %s", rows())
	}
}

func TestUpsertContractNeverRegresses(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	inTx(t, s, func(tx *Tx) error {
		return tx.UpsertContract(ctx, ContractRow{ID: "C1", Kind: "wasm", CurrentWasmHash: "bb", CreatedLedger: 10, UpdatedLedger: 20})
	})
	inTx(t, s, func(tx *Tx) error { // an older replay
		return tx.UpsertContract(ctx, ContractRow{ID: "C1", Kind: "wasm", CurrentWasmHash: "aa", CreatedLedger: 5, UpdatedLedger: 12})
	})
	if got := queryString(t, s, `SELECT created_ledger || '/' || updated_ledger FROM contracts WHERE contract_id = 'C1'`); got != "10/20" {
		t.Fatalf("created/updated = %s", got)
	}
	inTx(t, s, func(tx *Tx) error { return tx.SetContractArchived(ctx, "C1", true) })
	if got := queryString(t, s, `SELECT archived || current_wasm_hash FROM contracts WHERE contract_id = 'C1'`); got != "1bb" {
		t.Fatalf("archiving must touch only the flag: %s", got)
	}
}

func TestUnknownLedgersStayNull(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	for i := 0; i < 2; i++ { // the second pass is a replay
		inTx(t, s, func(tx *Tx) error {
			if err := tx.UpsertContract(ctx, ContractRow{ID: "C1", Kind: "wasm", CurrentWasmHash: "aa"}); err != nil {
				return err
			}
			return tx.UpsertExecRef(ctx, "C9", "v1", "aa", 0, false)
		})
	}
	if got := queryString(t, s, `SELECT COALESCE(updated_ledger, 'NULL') FROM contracts`); got != "NULL" {
		t.Fatalf("contracts.updated_ledger = %s, want NULL (unknown)", got)
	}
	if got := queryString(t, s, `SELECT COALESCE(updated_ledger, 'NULL') FROM exec_refs`); got != "NULL" {
		t.Fatalf("exec_refs.updated_ledger = %s, want NULL (unknown)", got)
	}
}

func TestRollbackLeavesNothing(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.SetLastLedger(ctx, 99); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.State(ctx, KeyLastLedger); err == nil {
		t.Fatal("rolled-back write is visible")
	}
}

func TestExecRefReplayNeverRegressesHash(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	inTx(t, s, func(tx *Tx) error { return tx.UpsertExecRef(ctx, "C9", "v1", "bb", 20, false) })
	inTx(t, s, func(tx *Tx) error { return tx.UpsertExecRef(ctx, "C9", "v1", "aa", 10, true) })
	if got := queryString(t, s, `SELECT wasm_hash || '/' || updated_ledger || '/' || archived FROM exec_refs`); got != "bb/20/0" {
		t.Fatalf("older replay regressed reference: %s", got)
	}
}

func TestWasmFetchQueueQueueing(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	inTx(t, s, func(tx *Tx) error {
		return tx.QueueWasmFetch(ctx, "aa", 42, "connection timeout", "2026-01-01T00:00:30Z")
	})
	count, err := s.CountWasmFetchQueue(ctx)
	if err != nil || count != 1 {
		t.Fatalf("count = %d, err = %v, want 1", count, err)
	}
	queued, err := s.ListWasmFetchQueue(ctx)
	if err != nil || len(queued) != 1 {
		t.Fatalf("queued = %v, err = %v", queued, err)
	}
	if queued[0].Hash != "aa" || queued[0].AttemptCount != 1 || queued[0].LastError != "connection timeout" || queued[0].NextRetryAt != "2026-01-01T00:00:30Z" {
		t.Fatalf("queued entry = %+v", queued[0])
	}
	if queued[0].LastAttemptAt != nil {
		t.Fatalf("LastAttemptAt should be nil on first queue, got %v", *queued[0].LastAttemptAt)
	}
	// Second queue call should increment attempt_count and update next_retry_at
	inTx(t, s, func(tx *Tx) error {
		return tx.QueueWasmFetch(ctx, "aa", 50, "still failing", "2026-01-01T00:01:00Z")
	})
	count, err = s.CountWasmFetchQueue(ctx)
	if err != nil || count != 1 {
		t.Fatalf("count after second queue = %d, err = %v, want 1", count, err)
	}
	queued, err = s.ListWasmFetchQueue(ctx)
	if err != nil || len(queued) != 1 || queued[0].AttemptCount != 2 {
		t.Fatalf("queued after second = %v, err = %v", queued, err)
	}
	if queued[0].LastAttemptAt != nil {
		t.Fatalf("LastAttemptAt should still be nil (QueueWasmFetch doesn't set it), got %v", *queued[0].LastAttemptAt)
	}
	var firstFailedLedger sql.NullInt64
	if err := s.DB.QueryRowContext(ctx, `SELECT first_failed_ledger FROM wasm_fetch_queue WHERE hash = ?`, "aa").Scan(&firstFailedLedger); err != nil ||
		!firstFailedLedger.Valid || firstFailedLedger.Int64 != 42 {
		t.Fatalf("first failed ledger = %v, err %v; want 42 retained from initial queueing", firstFailedLedger, err)
	}
}

func TestWasmFetchQueueRetrySuccess(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	inTx(t, s, func(tx *Tx) error {
		return tx.QueueWasmFetch(ctx, "aa", 42, "timeout", "2026-01-01T00:00:30Z")
	})
	inTx(t, s, func(tx *Tx) error {
		return tx.UpdateWasmFetchAttempt(ctx, "aa", "success", "2026-01-01T00:01:00Z")
	})
	queued, err := s.ListWasmFetchQueue(ctx)
	if err != nil || len(queued) != 1 {
		t.Fatalf("queued after update = %v, err = %v", queued, err)
	}
	if queued[0].AttemptCount != 2 || queued[0].LastAttemptAt == nil || queued[0].LastError != "success" {
		t.Fatalf("updated entry = %+v", queued[0])
	}
	// LastAttemptAt should be a valid RFC3339 timestamp (not the test's fixed time, but current time)
	if _, err := time.Parse(time.RFC3339, *queued[0].LastAttemptAt); err != nil {
		t.Fatalf("LastAttemptAt is not valid RFC3339: %v", *queued[0].LastAttemptAt)
	}
	// Remove on success
	inTx(t, s, func(tx *Tx) error {
		return tx.RemoveWasmFetch(ctx, "aa")
	})
	count, err := s.CountWasmFetchQueue(ctx)
	if err != nil || count != 0 {
		t.Fatalf("count after remove = %d, err = %v, want 0", count, err)
	}
}

func TestWasmFetchQueuePermanentFailure(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	inTx(t, s, func(tx *Tx) error {
		return tx.QueueWasmFetch(ctx, "aa", 42, "not found", "2026-01-01T00:00:30Z")
	})
	// Simulate multiple retries
	for i := 0; i < 5; i++ {
		inTx(t, s, func(tx *Tx) error {
			return tx.UpdateWasmFetchAttempt(ctx, "aa", "still not found", "2026-01-01T00:00:30Z")
		})
	}
	queued, err := s.ListWasmFetchQueue(ctx)
	if err != nil || len(queued) != 1 {
		t.Fatalf("queued after retries = %v, err = %v", queued, err)
	}
	if queued[0].AttemptCount != 6 {
		t.Fatalf("attempt count = %d, want 6", queued[0].AttemptCount)
	}
	if queued[0].LastAttemptAt == nil {
		t.Fatalf("LastAttemptAt should be set")
	}
	if _, err := time.Parse(time.RFC3339, *queued[0].LastAttemptAt); err != nil {
		t.Fatalf("LastAttemptAt is not valid RFC3339: %v", *queued[0].LastAttemptAt)
	}
	// Eventually remove after giving up
	inTx(t, s, func(tx *Tx) error {
		return tx.RemoveWasmFetch(ctx, "aa")
	})
	count, err := s.CountWasmFetchQueue(ctx)
	if err != nil || count != 0 {
		t.Fatalf("count after remove = %d, err = %v, want 0", count, err)
	}
}

func ptr32(v uint32) *uint32 { return &v }

func TestLiveUntilLedgerStoredAndKeptHighest(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	// First write: TTL = 500.
	inTx(t, s, func(tx *Tx) error {
		return tx.UpsertContract(ctx, ContractRow{ID: "C1", Kind: "wasm", UpdatedLedger: 10, LiveUntilLedger: ptr32(500)})
	})
	if got := queryString(t, s, `SELECT live_until_ledger FROM contracts WHERE contract_id = 'C1'`); got != "500" {
		t.Fatalf("live_until_ledger = %s, want 500", got)
	}
	// Extension: TTL raised to 1000.
	inTx(t, s, func(tx *Tx) error {
		return tx.UpsertContract(ctx, ContractRow{ID: "C1", Kind: "wasm", UpdatedLedger: 20, LiveUntilLedger: ptr32(1000)})
	})
	if got := queryString(t, s, `SELECT live_until_ledger FROM contracts WHERE contract_id = 'C1'`); got != "1000" {
		t.Fatalf("after extension = %s, want 1000", got)
	}
	// Replay with lower value must not shrink it.
	inTx(t, s, func(tx *Tx) error {
		return tx.UpsertContract(ctx, ContractRow{ID: "C1", Kind: "wasm", UpdatedLedger: 15, LiveUntilLedger: ptr32(600)})
	})
	if got := queryString(t, s, `SELECT live_until_ledger FROM contracts WHERE contract_id = 'C1'`); got != "1000" {
		t.Fatalf("replay regressed live_until_ledger to %s, want 1000", got)
	}
}

func TestLiveUntilLedgerNilDoesNotClearExisting(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	inTx(t, s, func(tx *Tx) error {
		return tx.UpsertContract(ctx, ContractRow{ID: "C1", Kind: "wasm", UpdatedLedger: 10, LiveUntilLedger: ptr32(500)})
	})
	// Second write has nil LiveUntilLedger — should preserve 500.
	inTx(t, s, func(tx *Tx) error {
		return tx.UpsertContract(ctx, ContractRow{ID: "C1", Kind: "wasm", UpdatedLedger: 20})
	})
	if got := queryString(t, s, `SELECT live_until_ledger FROM contracts WHERE contract_id = 'C1'`); got != "500" {
		t.Fatalf("nil update cleared live_until_ledger: got %s, want 500", got)
	}
}

func TestExpiringBeforeFilter(t *testing.T) {
	s, _ := openTest(t)
	ctx := context.Background()
	// C1: expires at ledger 100.
	inTx(t, s, func(tx *Tx) error {
		return tx.UpsertContract(ctx, ContractRow{ID: "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAACHTU", Kind: "wasm", UpdatedLedger: 10, LiveUntilLedger: ptr32(100)})
	})
	// C2: expires at ledger 200.
	inTx(t, s, func(tx *Tx) error {
		return tx.UpsertContract(ctx, ContractRow{ID: "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAGXCU", Kind: "wasm", UpdatedLedger: 10, LiveUntilLedger: ptr32(200)})
	})
	// C3: no TTL.
	inTx(t, s, func(tx *Tx) error {
		return tx.UpsertContract(ctx, ContractRow{ID: "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAALXKU", Kind: "wasm", UpdatedLedger: 10})
	})
	// Add declared claims so the default "declared" tier filter sees them.
	for _, h := range []string{"aa", "bb", "cc"} {
		inTx(t, s, func(tx *Tx) error {
			return tx.UpsertWasm(ctx, WasmRow{Hash: h, ParseStatus: "ok", ParserVersion: "1"})
		})
		inTx(t, s, func(tx *Tx) error {
			return tx.ReplaceClaims(ctx, h, "sep47-meta", []ClaimRow{{SEP: 41, RawToken: "41"}})
		})
	}
	hashes := []string{"aa", "bb", "cc"}
	ids := []string{"CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAACHTU", "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAGXCU", "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAALXKU"}
	for i, id := range ids {
		inTx(t, s, func(tx *Tx) error {
			return tx.UpsertContract(ctx, ContractRow{ID: id, Kind: "wasm", CurrentWasmHash: hashes[i], UpdatedLedger: 10})
		})
	}

	threshold := uint32(150)
	page, err := s.Contracts(ctx, Filter{ExpiringBefore: &threshold, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	// Only C1 (expires 100) is before 150; C2 (200) and C3 (nil) are excluded.
	if len(page.Contracts) != 1 || page.Contracts[0].ID != ids[0] {
		t.Fatalf("expiring_before=150: got %v, want [%s]", page.Contracts, ids[0])
	}
}
