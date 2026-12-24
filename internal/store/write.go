package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// Tx is one write transaction. The indexer writes each batch (a seed chunk
// or a range of ledgers) in a single Tx, so a crash leaves either all of it
// or none of it. Every write is idempotent: replaying a batch changes
// nothing. Insert statements are prepared once per transaction and reused,
// so a large seed pays the parse cost once instead of once per row.
type Tx struct {
	tx      *sql.Tx
	stmts   map[string]*sql.Stmt // prepared statements, keyed by query text
	failAt  int                  // test-only: fail at the N-th exec call (1-based)
	callNum int                  // test-only: counter for exec calls
}

// Begin starts a write transaction.
func (s *Store) Begin(ctx context.Context) (*Tx, error) {
	if s.readOnly {
		return nil, errors.New("store: read-only")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, beginErr(ctx, err)
	}
	return &Tx{tx: tx, stmts: map[string]*sql.Stmt{}}, nil
}

// beginErr reports a failed BeginTx. When the context ends while the
// transaction opens, SQLite interrupts the statement and the driver reports
// SQLITE_INTERRUPT ("interrupted (9)"), not the context's error, so a
// cancellation would read as a database failure and callers testing
// errors.Is(err, context.Canceled) would miss it. When ctx has ended, its
// error is the one wrapped; the driver's message is kept for the log.
func beginErr(ctx context.Context, err error) error {
	if cerr := ctx.Err(); cerr != nil {
		return fmt.Errorf("begin: %w (%v)", cerr, err)
	}
	return fmt.Errorf("begin: %w", err)
}

// BeginWithFailAt starts a write transaction that will fail at the N-th
// exec call. For test use only.
func (s *Store) BeginWithFailAt(ctx context.Context, failAt int) (*Tx, error) {
	if s.readOnly {
		return nil, errors.New("store: read-only")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, beginErr(ctx, err)
	}
	return &Tx{tx: tx, stmts: map[string]*sql.Stmt{}, failAt: failAt}, nil
}

// Commit commits the transaction and closes all prepared statements.
func (t *Tx) Commit() error {
	err := t.tx.Commit()
	t.closeStmts()
	return err
}

// Rollback abandons the transaction; it is a no-op after Commit.
func (t *Tx) Rollback() error {
	err := t.tx.Rollback()
	t.closeStmts()
	if errors.Is(err, sql.ErrTxDone) {
		return nil
	}
	return err
}

// closeStmts closes every prepared statement owned by the transaction.
// Database/sql closes them on commit/rollback too, but closing explicitly
// releases server-side resources as soon as the batch ends.
func (t *Tx) closeStmts() {
	for _, s := range t.stmts {
		_ = s.Close()
	}
	t.stmts = nil
}

func (t *Tx) exec(ctx context.Context, what, q string, args ...any) error {
	_, err := t.execResult(ctx, what, q, args...)
	return err
}

// execResult is exec for a caller that needs the result, such as the
// number of rows an UPDATE changed.
func (t *Tx) execResult(ctx context.Context, what, q string, args ...any) (sql.Result, error) {
	t.callNum++
	if t.failAt > 0 && t.callNum == t.failAt {
		return nil, fmt.Errorf("injected failure at exec #%d (%s)", t.failAt, what)
	}
	stmt, err := t.statement(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("%s: prepare %s: %w", what, q, err)
	}
	res, err := stmt.ExecContext(ctx, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return res, nil
}

// statement prepares q once per transaction and caches the statement. The
// same query text reuses the prepared statement, so a seed that inserts
// thousands of claims pays the parse cost once per transaction instead of
// once per row.
func (t *Tx) statement(ctx context.Context, q string) (*sql.Stmt, error) {
	if s, ok := t.stmts[q]; ok {
		return s, nil
	}
	s, err := t.tx.PrepareContext(ctx, q)
	if err != nil {
		return nil, err
	}
	t.stmts[q] = s
	return s, nil
}

// Exec runs raw SQL inside the transaction. It goes through the same
// prepared-statement cache as every other write, so it is idempotent-safe
// and counts toward the transaction's exec-call budget. Tests use it to
// build inconsistent states directly in SQL (§5.8).
func (t *Tx) Exec(ctx context.Context, q string, args ...any) error {
	return t.exec(ctx, "raw "+q, q, args...)
}

// SetState writes a sync_state value inside the transaction.
func (t *Tx) SetState(ctx context.Context, key, value string) error {
	return t.exec(ctx, "set "+key,
		`INSERT INTO sync_state (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
}

// State reads a sync_state value inside the transaction. Use this, not
// Store.State, while a write transaction is open: the writer has a single
// connection, so a query outside the transaction would wait for it forever.
func (t *Tx) State(ctx context.Context, key string) (string, error) {
	var v string
	err := t.tx.QueryRowContext(ctx, `SELECT value FROM sync_state WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("sync_state %s: %w", key, ErrNotFound)
	}
	if err != nil {
		return "", fmt.Errorf("sync_state %s: %w", key, err)
	}
	return v, nil
}

// SetLastLedger records the last ledger fully applied.
func (t *Tx) SetLastLedger(ctx context.Context, l uint32) error {
	return t.SetState(ctx, KeyLastLedger, strconv.FormatUint(uint64(l), 10))
}

// WasmRow is one row of the wasm table.
type WasmRow struct {
	Hash            string
	SizeBytes       int
	FirstSeenLedger uint32
	HasMeta         bool
	HasSpec         bool
	SEPEntryCount   int
	MetaJSON        string // JSON array of {"key","value"}; "" for NULL
	FunctionsJSON   string // JSON array of sepmeta.FnSig; "" for NULL
	// InterfaceVersion and InterfacePrerelease are from contractenvmetav0.
	// nil means the section is absent or unreadable, which is stored as
	// NULL, never as 0.
	InterfaceVersion    *uint32
	InterfacePrerelease *uint32
	ParseStatus         string
	ParseError          string
	ParserVersion       string
}

// UpsertWasm inserts or updates a Wasm row. first_seen_ledger keeps the
// earliest value ever written. An "archived" row never overwrites a parsed
// one: the indexer keeps the last known data when code is archived
// (CLAUDE.md §5.9).
func (t *Tx) UpsertWasm(ctx context.Context, w WasmRow) error {
	return t.exec(ctx, "upsert wasm "+w.Hash, `
INSERT INTO wasm (hash, size_bytes, first_seen_ledger, has_meta, has_spec, sep_entry_count, meta_json, functions_json, interface_version, interface_prerelease, parse_status, parse_error, parser_version)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (hash) DO UPDATE SET
  first_seen_ledger = CASE
    WHEN wasm.first_seen_ledger IS NULL THEN excluded.first_seen_ledger
    WHEN excluded.first_seen_ledger IS NULL THEN wasm.first_seen_ledger
    ELSE min(wasm.first_seen_ledger, excluded.first_seen_ledger) END,
  size_bytes      = CASE WHEN excluded.parse_status = 'archived' THEN wasm.size_bytes      ELSE excluded.size_bytes END,
  has_meta        = CASE WHEN excluded.parse_status = 'archived' THEN wasm.has_meta        ELSE excluded.has_meta END,
  has_spec        = CASE WHEN excluded.parse_status = 'archived' THEN wasm.has_spec        ELSE excluded.has_spec END,
  sep_entry_count = CASE WHEN excluded.parse_status = 'archived' THEN wasm.sep_entry_count ELSE excluded.sep_entry_count END,
  meta_json       = CASE WHEN excluded.parse_status = 'archived' THEN wasm.meta_json       ELSE excluded.meta_json END,
  functions_json  = CASE WHEN excluded.parse_status = 'archived' THEN wasm.functions_json  ELSE excluded.functions_json END,
  interface_version    = CASE WHEN excluded.parse_status = 'archived' THEN wasm.interface_version    ELSE excluded.interface_version END,
  interface_prerelease = CASE WHEN excluded.parse_status = 'archived' THEN wasm.interface_prerelease ELSE excluded.interface_prerelease END,
  parse_error     = CASE WHEN excluded.parse_status = 'archived' AND wasm.parse_status <> 'archived' THEN wasm.parse_error ELSE excluded.parse_error END,
  parser_version  = CASE WHEN excluded.parse_status = 'archived' AND wasm.parse_status <> 'archived' THEN wasm.parser_version ELSE excluded.parser_version END,
  parse_status    = CASE WHEN excluded.parse_status = 'archived' AND wasm.parse_status <> 'archived' THEN wasm.parse_status ELSE excluded.parse_status END`,
		w.Hash, nullInt(w.SizeBytes, w.ParseStatus != "archived"), nullLedger(w.FirstSeenLedger), w.HasMeta, w.HasSpec, w.SEPEntryCount,
		nullStr(w.MetaJSON), nullStr(w.FunctionsJSON), nullUint32(w.InterfaceVersion), nullUint32(w.InterfacePrerelease),
		w.ParseStatus, nullStr(w.ParseError), w.ParserVersion)
}

// ClaimRow is one wasm_claims row.
type ClaimRow struct {
	SEP      int
	RawToken string
	Anomaly  string
}

// ReplaceClaims sets the claims one source makes for a Wasm. Claims the
// source no longer makes (after a parser change) are removed; the rest are
// upserted. Callers never call it for archived code, so archival never
// deletes claims.
func (t *Tx) ReplaceClaims(ctx context.Context, hash, source string, claims []ClaimRow) error {
	keep, err := json.Marshal(seps(claims))
	if err != nil {
		return err
	}
	if err := t.exec(ctx, "prune claims "+hash,
		`DELETE FROM wasm_claims WHERE wasm_hash = ? AND source = ? AND sep NOT IN (SELECT value FROM json_each(?))`,
		hash, source, string(keep)); err != nil {
		return err
	}
	for _, c := range claims {
		if err := t.exec(ctx, "upsert claim "+hash, `
INSERT INTO wasm_claims (wasm_hash, sep, source, raw_token, anomaly) VALUES (?, ?, ?, ?, ?)
ON CONFLICT (wasm_hash, sep, source) DO UPDATE SET raw_token = excluded.raw_token, anomaly = excluded.anomaly`,
			hash, c.SEP, source, c.RawToken, nullStr(c.Anomaly)); err != nil {
			return err
		}
	}
	return nil
}

func seps(cs []ClaimRow) []int {
	out := make([]int, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.SEP)
	}
	return out
}

// AnomalyRow is a token that produced no SEP.
type AnomalyRow struct {
	RawToken string
	Anomaly  string
}

// ReplaceAnomalies sets a Wasm's parse anomalies (tokens producing no SEP).
func (t *Tx) ReplaceAnomalies(ctx context.Context, hash string, rows []AnomalyRow) error {
	if err := t.exec(ctx, "clear anomalies "+hash, `DELETE FROM parse_anomalies WHERE wasm_hash = ?`, hash); err != nil {
		return err
	}
	for _, a := range rows {
		if err := t.exec(ctx, "insert anomaly "+hash,
			`INSERT INTO parse_anomalies (wasm_hash, raw_token, anomaly) VALUES (?, ?, ?) ON CONFLICT (wasm_hash, raw_token) DO NOTHING`,
			hash, a.RawToken, a.Anomaly); err != nil {
			return err
		}
	}
	return nil
}

// MatchRow is one interface_matches row; the JSON fields are pre-encoded.
type MatchRow struct {
	Hash                string
	SEP                 int
	RulesetVersion      string
	RuleFileSHA256      string // SHA-256 of the rule file used for this match
	Status              string
	OKCount             int
	MissingJSON         string
	MismatchedJSON      string
	MatchedVariantsJSON string
	ComputedAt          string // RFC 3339 UTC
	// MatchedVersion is the newest version of the SEP the Wasm implements
	// (match.Versions.Highest), "" for NULL: none, no_spec, or computed by
	// an indexer without versions. It is derived data, so a rewrite always
	// replaces it rather than keeping an older value.
	MatchedVersion string
}

// UpsertMatch writes one match result.
func (t *Tx) UpsertMatch(ctx context.Context, m MatchRow) error {
	return t.exec(ctx, "upsert match "+m.Hash, `
INSERT INTO interface_matches (wasm_hash, sep, ruleset_version, rule_file_sha256, status, ok_count, missing_json, mismatched_json, matched_variants_json, computed_at, matched_version)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (wasm_hash, sep, ruleset_version) DO UPDATE SET
  status = excluded.status, ok_count = excluded.ok_count, missing_json = excluded.missing_json,
  mismatched_json = excluded.mismatched_json, matched_variants_json = excluded.matched_variants_json,
  matched_version = excluded.matched_version,
  computed_at = CASE WHEN interface_matches.status = excluded.status AND interface_matches.ok_count = excluded.ok_count
                      AND interface_matches.missing_json = excluded.missing_json AND interface_matches.mismatched_json = excluded.mismatched_json
                      THEN interface_matches.computed_at ELSE excluded.computed_at END`,
		m.Hash, m.SEP, m.RulesetVersion, m.RuleFileSHA256, m.Status, m.OKCount, m.MissingJSON, m.MismatchedJSON, m.MatchedVariantsJSON, m.ComputedAt, nullStr(m.MatchedVersion))
}

// SetMatchedVersion replaces the stored matched_version of one verdict, ""
// for NULL, and reports whether a row was there to update. --recompute uses
// it to fill rows written before migration 0010 and to refresh rows after
// a release ships another historical rule file, without touching the
// verdict itself.
func (t *Tx) SetMatchedVersion(ctx context.Context, hash string, sep int, rulesetVersion, version string) (bool, error) {
	res, err := t.execResult(ctx, "set matched version "+hash, `UPDATE interface_matches SET matched_version = ? WHERE wasm_hash = ? AND sep = ? AND ruleset_version = ?`,
		nullStr(version), hash, sep, rulesetVersion)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("set matched version %s: %w", hash, err)
	}
	return n == 1, nil
}

// ContractRow is the current state of a contract.
type ContractRow struct {
	ID              string
	Kind            string // wasm | wasm_ref | sac
	CurrentWasmHash string // "" for NULL
	ExecRefOwner    string
	ExecRefTag      string
	SACAsset        string
	CreatedLedger   uint32 // 0 for unknown
	UpdatedLedger   uint32
	LiveUntilLedger *uint32 // NULL if not yet observed
	Archived        bool
	// CreatedTxHash and CreatedSourceAccount carry provenance from the ingest
	// layer to SetVersion. They are not persisted to the contracts table.
	CreatedTxHash        string
	CreatedSourceAccount string
}

// UpsertContract writes a contract's current state. created_ledger keeps
// the first known value; updated_ledger never moves backwards, so replaying
// an older batch cannot regress it. live_until_ledger keeps the highest value
// seen: a TTL extension never shrinks it, and a row without a TTL keeps the
// stored value.
func (t *Tx) UpsertContract(ctx context.Context, c ContractRow) error {
	var liveUntil any
	if c.LiveUntilLedger != nil {
		liveUntil = *c.LiveUntilLedger
	}
	return t.exec(ctx, "upsert contract "+c.ID, `
INSERT INTO contracts (contract_id, kind, current_wasm_hash, exec_ref_owner, exec_ref_tag, sac_asset, created_ledger, updated_ledger, live_until_ledger, archived)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT (contract_id) DO UPDATE SET
  kind = excluded.kind, current_wasm_hash = excluded.current_wasm_hash,
  exec_ref_owner = excluded.exec_ref_owner, exec_ref_tag = excluded.exec_ref_tag,
  sac_asset = COALESCE(excluded.sac_asset, contracts.sac_asset),
  created_ledger = COALESCE(contracts.created_ledger, excluded.created_ledger),
  updated_ledger = CASE WHEN excluded.updated_ledger IS NULL THEN contracts.updated_ledger
                        WHEN contracts.updated_ledger IS NULL THEN excluded.updated_ledger
                        ELSE max(contracts.updated_ledger, excluded.updated_ledger) END,
  live_until_ledger = CASE WHEN excluded.live_until_ledger IS NULL THEN contracts.live_until_ledger
                           WHEN contracts.live_until_ledger IS NULL THEN excluded.live_until_ledger
                           ELSE max(contracts.live_until_ledger, excluded.live_until_ledger) END,
  archived = excluded.archived
WHERE contracts.updated_ledger IS NULL OR excluded.updated_ledger IS NULL OR excluded.updated_ledger >= contracts.updated_ledger`,
		c.ID, c.Kind, nullStr(c.CurrentWasmHash), nullStr(c.ExecRefOwner), nullStr(c.ExecRefTag), nullStr(c.SACAsset),
		nullLedger(c.CreatedLedger), nullLedger(c.UpdatedLedger), liveUntil, c.Archived)
}

// SetContractArchived marks a contract archived or live without touching
// anything else: archival never deletes claims or history.
func (t *Tx) SetContractArchived(ctx context.Context, id string, archived bool) error {
	return t.exec(ctx, "archive contract "+id, `UPDATE contracts SET archived = ? WHERE contract_id = ?`, archived, id)
}

// Version is one contract_versions row.
type Version struct {
	ContractID           string
	WasmHash             string // "" for NULL
	ExecRefOwner         string
	ExecRefTag           string
	FromLedger           uint32
	ToLedger             uint32 // 0 while current
	CreatedTxHash        string // "" for NULL; lowercase hex of the tx that opened this version
	CreatedSourceAccount string // "" for NULL; G-address of that tx's source account
}

// CurrentVersion returns a contract's open version row.
func (t *Tx) CurrentVersion(ctx context.Context, id string) (Version, error) {
	var v Version
	var hash, owner, tag sql.NullString
	var from int64
	err := t.tx.QueryRowContext(ctx, `SELECT wasm_hash, exec_ref_owner, exec_ref_tag, from_ledger FROM contract_versions
		WHERE contract_id = ? AND to_ledger IS NULL`, id).Scan(&hash, &owner, &tag, &from)
	if errors.Is(err, sql.ErrNoRows) {
		return Version{}, fmt.Errorf("current version of %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return Version{}, fmt.Errorf("current version of %s: %w", id, err)
	}
	l, err := toLedger(from)
	if err != nil {
		return Version{}, err
	}
	v = Version{ContractID: id, WasmHash: hash.String, ExecRefOwner: owner.String, ExecRefTag: tag.String, FromLedger: l}
	return v, nil
}

// SetVersion makes v the contract's current version as of v.FromLedger.
// If the open row already has the same code and reference, nothing changes
// (idempotent replay). Otherwise the open row is closed at v.FromLedger and
// a new one opened — that is an upgrade. A row already starting at
// v.FromLedger is updated in place, so re-applying a ledger never creates a
// second row.
func (t *Tx) SetVersion(ctx context.Context, v Version) (changed bool, err error) {
	cur, err := t.CurrentVersion(ctx, v.ContractID)
	switch {
	case errors.Is(err, ErrNotFound):
	case err != nil:
		return false, err
	case cur.WasmHash == v.WasmHash && cur.ExecRefOwner == v.ExecRefOwner && cur.ExecRefTag == v.ExecRefTag:
		return false, nil
	case cur.FromLedger == v.FromLedger:
		return true, t.exec(ctx, "rewrite version "+v.ContractID, `UPDATE contract_versions
			SET wasm_hash = ?, exec_ref_owner = ?, exec_ref_tag = ? WHERE contract_id = ? AND from_ledger = ?`,
			nullStr(v.WasmHash), nullStr(v.ExecRefOwner), nullStr(v.ExecRefTag), v.ContractID, v.FromLedger)
	case v.FromLedger < cur.FromLedger:
		// An older ledger replayed after a newer one: history is already
		// ahead, so leave it.
		return false, nil
	default:
		if err := t.exec(ctx, "close version "+v.ContractID,
			`UPDATE contract_versions SET to_ledger = ? WHERE contract_id = ? AND to_ledger IS NULL`, v.FromLedger, v.ContractID); err != nil {
			return false, err
		}
	}
	return true, t.exec(ctx, "open version "+v.ContractID, `INSERT INTO contract_versions
		(contract_id, wasm_hash, exec_ref_owner, exec_ref_tag, from_ledger, to_ledger, created_tx_hash, created_source_account)
		VALUES (?, ?, ?, ?, ?, NULL, ?, ?)
		ON CONFLICT (contract_id, from_ledger) DO UPDATE SET wasm_hash = excluded.wasm_hash,
		  exec_ref_owner = excluded.exec_ref_owner, exec_ref_tag = excluded.exec_ref_tag, to_ledger = NULL`,
		v.ContractID, nullStr(v.WasmHash), nullStr(v.ExecRefOwner), nullStr(v.ExecRefTag), v.FromLedger,
		nullStr(v.CreatedTxHash), nullStr(v.CreatedSourceAccount))
}

// UpsertExecRef records a CAP-85 reference entry's current hash.
func (t *Tx) UpsertExecRef(ctx context.Context, owner, tag, hash string, ledger uint32, archived bool) error {
	return t.exec(ctx, "upsert exec ref", `
INSERT INTO exec_refs (owner_contract_id, tag, wasm_hash, updated_ledger, archived) VALUES (?, ?, ?, ?, ?)
ON CONFLICT (owner_contract_id, tag) DO UPDATE SET
  wasm_hash = COALESCE(excluded.wasm_hash, exec_refs.wasm_hash),
  updated_ledger = CASE WHEN excluded.updated_ledger IS NULL THEN exec_refs.updated_ledger
                        WHEN exec_refs.updated_ledger IS NULL THEN excluded.updated_ledger
                        ELSE max(exec_refs.updated_ledger, excluded.updated_ledger) END,
  archived = excluded.archived
WHERE exec_refs.updated_ledger IS NULL OR excluded.updated_ledger IS NULL OR excluded.updated_ledger >= exec_refs.updated_ledger`,
		owner, tag, nullStr(hash), nullLedger(ledger), archived)
}

// HasWasm on the store reads committed state outside any batch, so Wasm
// prefetching can skip hashes already indexed before a transaction opens.
func (s *Store) HasWasm(ctx context.Context, hash string) (bool, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM wasm WHERE hash = ?`, hash).Scan(&n)
	return n > 0, err
}

// HasWasm reports whether a Wasm row exists in any status, archived
// included, so the indexer fetches each hash once. Re-fetching code that
// comes back from the archive is driven by the ledger's Restored change
// (incremental sync), not by every batch that mentions the hash.
func (t *Tx) HasWasm(ctx context.Context, hash string) (bool, error) {
	var n int
	err := t.tx.QueryRowContext(ctx, `SELECT count(*) FROM wasm WHERE hash = ?`, hash).Scan(&n)
	return n > 0, err
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullLedger(l uint32) any {
	if l == 0 {
		return nil
	}
	return int64(l)
}

func nullUint32(v *uint32) any {
	if v == nil {
		return nil
	}
	return int64(*v)
}

func nullInt(n int, valid bool) any {
	if !valid {
		return nil
	}
	return n
}

// WasmFetchQueueRow is one row of the wasm_fetch_queue table.
type WasmFetchQueueRow struct {
	Hash          string  // hex
	FirstFailedAt string  // RFC3339
	LastAttemptAt *string // RFC3339, NULL if never retried
	AttemptCount  int
	NextRetryAt   string // RFC3339
	LastError     string
}

// QueueWasmFetch adds a hash to the retry queue, or updates an existing
// entry's error and next_retry_at. firstFailedLedger records the ledger being
// indexed when the first fetch failed; zero means that the ledger is unknown.
func (t *Tx) QueueWasmFetch(ctx context.Context, hash string, firstFailedLedger uint32, errorMsg, nextRetryAt string) error {
	return t.exec(ctx, "queue wasm fetch "+hash, `
INSERT INTO wasm_fetch_queue (hash, first_failed_at, first_failed_ledger, last_attempt_at, attempt_count, next_retry_at, last_error)
VALUES (?, ?, ?, NULL, 1, ?, ?)
ON CONFLICT (hash) DO UPDATE SET
  last_error = excluded.last_error,
  next_retry_at = excluded.next_retry_at,
  attempt_count = wasm_fetch_queue.attempt_count + 1`,
		hash, timeNowRFC3339(), nullLedger(firstFailedLedger), nextRetryAt, errorMsg)
}

// UpdateWasmFetchAttempt records a retry attempt for a queued hash.
func (t *Tx) UpdateWasmFetchAttempt(ctx context.Context, hash, errorMsg, nextRetryAt string) error {
	return t.exec(ctx, "update wasm fetch attempt "+hash, `
UPDATE wasm_fetch_queue SET
  last_attempt_at = ?,
  attempt_count = attempt_count + 1,
  next_retry_at = ?,
  last_error = ?
WHERE hash = ?`,
		timeNowRFC3339(), nextRetryAt, errorMsg, hash)
}

// RemoveWasmFetch removes a hash from the queue (success or permanent failure).
func (t *Tx) RemoveWasmFetch(ctx context.Context, hash string) error {
	return t.exec(ctx, "remove wasm fetch "+hash, `DELETE FROM wasm_fetch_queue WHERE hash = ?`, hash)
}

// ListWasmFetchQueue returns all queued hashes with their metadata.
func (t *Tx) ListWasmFetchQueue(ctx context.Context) ([]WasmFetchQueueRow, error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT hash, first_failed_at, last_attempt_at, attempt_count, next_retry_at, last_error FROM wasm_fetch_queue ORDER BY next_retry_at`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []WasmFetchQueueRow
	for rows.Next() {
		var r WasmFetchQueueRow
		var lastAttempt sql.NullString
		if err := rows.Scan(&r.Hash, &r.FirstFailedAt, &lastAttempt, &r.AttemptCount, &r.NextRetryAt, &r.LastError); err != nil {
			return nil, err
		}
		if lastAttempt.Valid {
			r.LastAttemptAt = &lastAttempt.String
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// CountWasmFetchQueue returns the number of queued hashes.
func (t *Tx) CountWasmFetchQueue(ctx context.Context) (int, error) {
	var n int
	err := t.tx.QueryRowContext(ctx, `SELECT count(*) FROM wasm_fetch_queue`).Scan(&n)
	return n, err
}

// timeNowRFC3339 returns the current time in RFC3339 format.
// It is a variable so tests can override it.
var timeNowRFC3339 = func() string {
	return time.Now().UTC().Format(time.RFC3339)
}

// toLedger converts a stored INTEGER to a ledger number at the store
// boundary (CLAUDE.md §8), rejecting values that cannot be ledgers.
func toLedger(v int64) (uint32, error) {
	if v < 0 || v > int64(^uint32(0)) {
		return 0, fmt.Errorf("stored ledger %d out of range", v)
	}
	return uint32(v), nil
}
