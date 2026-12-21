package store

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
)

// Statistics exposes adoption and gap counts from the same database snapshot.
// Anomalies count stored tokens across all indexed code, including old versions.
type Statistics struct {
	Network           string         `json:"network"`
	Adoption          Totals         `json:"adoption"`
	Anomalies         map[string]int `json:"anomalies"`
	ArchivedContracts int            `json:"archived_contracts"`
	TotalContracts    int            `json:"total_contracts"`
	LastLedger        uint32         `json:"last_ledger"`
	// LastProtocol is the protocol last_ledger closed under; null until a
	// sync batch has recorded one (a seed-only index has none).
	LastProtocol      *uint32        `json:"last_protocol"`
	RulesetVersions   map[int]string `json:"ruleset_versions"`
	ParserVersion     string         `json:"parser_version"`
	QueuedWasmFetches int            `json:"queued_wasm_fetches"`
	// OldestQueuedWasmLedger is the lowest recorded first-failure ledger among
	// queued fetches. It is nil if the queue is empty or any row has no known
	// originating ledger, so the index does not infer a partial ordering.
	OldestQueuedWasmLedger *uint32 `json:"oldest_queued_wasm_ledger"`
}

// Stats reads adoption, anomalies, archival and last sync without RPC or writes.
func (s *Store) Stats(ctx context.Context, network string, rulesets map[int]string) (Statistics, error) {
	d := Statistics{Network: network, Anomalies: map[string]int{}, RulesetVersions: rulesets, ParserVersion: sepmeta.ParserVersion}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return d, err
	}
	defer func() { _ = tx.Rollback() }()
	d.LastLedger, err = readLedger(ctx, tx)
	if err != nil {
		return d, err
	}
	if p, ok, perr := readProtocol(ctx, tx); perr != nil {
		return d, perr
	} else if ok {
		d.LastProtocol = &p
	}
	d.Adoption, err = totals(ctx, tx, rulesets[41], false)
	if err != nil {
		return d, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(sum(archived),0),count(*) FROM contracts`).Scan(&d.ArchivedContracts, &d.TotalContracts); err != nil {
		return d, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM wasm_fetch_queue`).Scan(&d.QueuedWasmFetches); err != nil {
		return d, err
	}
	var oldest sql.NullInt64
	if err = tx.QueryRowContext(ctx, `SELECT CASE
		WHEN EXISTS (SELECT 1 FROM wasm_fetch_queue WHERE first_failed_ledger IS NULL) THEN NULL
		ELSE (SELECT min(first_failed_ledger) FROM wasm_fetch_queue)
		END`).Scan(&oldest); err != nil {
		return d, err
	}
	if oldest.Valid {
		ledger, ledgerErr := toLedger(oldest.Int64)
		if ledgerErr != nil {
			return d, fmt.Errorf("lowest queued Wasm fetch ledger: %w", ledgerErr)
		}
		if ledger == 0 {
			return d, fmt.Errorf("lowest queued Wasm fetch ledger is zero")
		}
		d.OldestQueuedWasmLedger = &ledger
	}
	rows, err := tx.QueryContext(ctx, `SELECT anomaly,count(*) FROM (SELECT anomaly FROM parse_anomalies UNION ALL SELECT anomaly FROM wasm_claims WHERE anomaly IS NOT NULL) GROUP BY anomaly ORDER BY anomaly`)
	if err != nil {
		return d, err
	}
	for rows.Next() {
		var a string
		var n int
		if err = rows.Scan(&a, &n); err != nil {
			break
		}
		d.Anomalies[a] = n
	}
	if err == nil {
		err = rows.Err()
	}
	_ = rows.Close()
	if err != nil {
		return d, err
	}
	return d, tx.Commit()
}
