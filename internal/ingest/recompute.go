package ingest

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Soroban-CII/soroindex/internal/match"
	"github.com/Soroban-CII/soroindex/internal/store"
	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
	"github.com/Soroban-CII/soroindex/rules"
)

// RecomputeStats summarizes a --recompute run.
type RecomputeStats struct {
	Recomputed   int // matched again from functions_json
	NoSpec       int // parsed, no spec: recorded as no_spec
	NeedsRefetch int // has a spec but no functions_json (analyzed before migration 0002)
	NeverParsed  int // archived before it could ever be parsed: nothing to match
	HashChanged  int // rule file SHA-256 changed, stale match
	// VersionsRefreshed counts verdicts under the loaded ruleset versions
	// whose stored matched_version was filled in or corrected: rows written
	// before migration 0010, or after a release added a historical rule
	// file. It stays 0 without Versions.
	VersionsRefreshed int
}

// Recompute re-runs the matcher for every Wasm that has no match row under
// the loaded ruleset versions, from stored functions_json, without fetching
// anything (CLAUDE.md §5.9 step 6). Rows for older ruleset versions are
// left in place as history. Each rule file is one transaction.
// Additionally, --recompute treats a rule file SHA-256 change as stale even
// if the ruleset_version label is unchanged (CLAUDE.md §5.9, amended 2026-10-07).
// The counts in RecomputeStats are per (Wasm, rule file) pair.
// Additionally, it now fetches and re-analyzes Wasm that have a spec but no
// stored functions_json (i.e. analyzed before migration 0002). Their
// functions_json is refreshed and their interface_matches rows are updated.
// Archived code is reported, not deleted.
// The re-fetch is invoked from sync --recompute with the new --refetch-functions
// flag; when no flag is set the old behaviour (just reading from stored JSON)
// is preserved.
func (ix *Indexer) Recompute(ctx context.Context, refetch bool) (RecomputeStats, error) {
	var st RecomputeStats
	for _, rf := range ix.Rules {
		var stale2 []store.StaleWasm
		// A Wasm can be stale both by version and by rule file hash; match it
		// once per rule file. The set is per rule file because each SEP's row
		// is separate: a Wasm recomputed for one SEP is still stale for the
		// next one whose version moved.
		seen := map[string]bool{}

		// Find Wasm that lack a match row for the current ruleset version.
		// A rule file's partial_threshold (#246) is part of the file, so a
		// changed threshold changes its SHA-256 and staleByHashChange below
		// finds the rows it affects.
		stale, err := ix.Store.StaleForRuleset(ctx, rf.SEP, rf.RulesetVersion)
		if err != nil {
			return st, err
		}
		for _, w := range stale {
			if seen[w.Hash] {
				continue
			}
			seen[w.Hash] = true
			stale2 = append(stale2, w)
		}

		// Also find Wasm whose rule file SHA-256 has changed (or is unknown).
		// Compute the current rule file's SHA-256 and compare with stored values.
		hashChanged, err := ix.findWasmWithHashChange(ctx, rf.SEP, rf.RulesetVersion)
		if err != nil {
			return st, err
		}
		for _, w := range hashChanged {
			if seen[w.Hash] {
				continue
			}
			seen[w.Hash] = true
			stale2 = append(stale2, w)
		}

		// If --refetch-functions, also fetch Wasm with a spec but no
		// stored functions_json (analyzed before migration 0002).
		if refetch {
			refetched, _, err := ix.refetchMissingFunctions(ctx)
			if err != nil {
				return st, err
			}
			st.NeedsRefetch = refetched
		}

		tx, err := ix.Store.Begin(ctx)
		if err != nil {
			return st, err
		}
		for _, w := range stale2 {
			var res match.Result
			var fns []sepmeta.FnSig
			switch {
			case !w.HasSpec && w.ParseStatus == ParseArchived:
				st.NeverParsed++
				continue
			case !w.HasSpec:
				res = match.NoSpec(rf)
				st.NoSpec++
			case w.FunctionsJSON == "":
				st.NeedsRefetch++
				continue
			default:
				if err := json.Unmarshal([]byte(w.FunctionsJSON), &fns); err != nil {
					_ = tx.Rollback() // the decode error is the one to report
					return st, fmt.Errorf("functions_json of %s: %w", w.Hash, err)
				}
				res = ix.Matcher.Match(fns, rf)
				st.Recomputed++
			}
			if err := ix.writeMatches(ctx, tx, w.Hash, []match.Result{res}, fns); err != nil {
				_ = tx.Rollback() // the write error is the one to report
				return st, err
			}
		}
		if err := tx.Commit(); err != nil {
			return st, err
		}
		n, err := ix.refreshVersions(ctx, rf)
		if err != nil {
			return st, err
		}
		st.VersionsRefreshed += n
	}
	var versions []string
	for _, rf := range ix.Rules {
		versions = append(versions, rf.RulesetVersion)
	}
	return st, ix.Store.SetState(ctx, store.KeyRulesetVersions, strings.Join(versions, ","))
}

// refetchMissingFunctions finds Wasm rows that have a spec (has_spec=1) but no
// stored functions_json (analyzed before migration 0002). It fetches their code
// from the RPC, re-analyzes them, and stores the new functions_json. It returns
// the count of hashes fetched, re-analyzed, and any that failed.
// Archived code is reported (written as archived) but not deleted.
func (ix *Indexer) refetchMissingFunctions(ctx context.Context) (int, int, error) {
	// Query for Wasm that have a spec but no stored functions_json.
	rows, err := ix.Store.DB.QueryContext(ctx, `SELECT w.hash, w.has_spec, w.functions_json, w.parse_status FROM wasm w WHERE w.has_spec = 1 AND w.functions_json IS NULL`)
	if err != nil {
		return 0, 0, fmt.Errorf("refetch missing functions: %w", err)
	}
	defer func() { _ = rows.Close() }() // read-only cursor

	var out []string
	for rows.Next() {
		var h string
		var hasSpec int
		var fnJSON sql.NullString
		var parseStatus string
		if err := rows.Scan(&h, &hasSpec, &fnJSON, &parseStatus); err != nil {
			return 0, 0, fmt.Errorf("refetch missing functions: %w", err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return 0, 0, fmt.Errorf("refetch missing functions: %w", err)
	}

	if len(out) == 0 {
		return 0, 0, nil
	}

	// Fetch their code from the RPC.
	code, err := FetchCodeWith(ctx, ix.RPC, out, ix.workers(), ix.XDR)
	if err != nil {
		return 0, 0, err
	}

	// Re-analyze each fetched wasm and store the new functions_json.
	// Use one transaction so all writes are atomic.
	tx, err := ix.Store.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	reanalyzed := 0
	failed := 0
	for _, h := range out {
		c := code[h]
		if c.Archived {
			// Write as archived; keep functions_json as NULL.
			// UpsertWasm is only available on Tx, not Store directly.
			// We need to use tx.UpsertWasm but that's not accessible here.
			// Instead, write directly via the store's DB.
			if _, err := ix.Store.DB.Exec(`INSERT INTO wasm (hash, size_bytes, first_seen_ledger, has_meta, has_spec, sep_entry_count, meta_json, functions_json, interface_version, interface_prerelease, parse_status, parse_error, parser_version) VALUES (?, ?, NULL, 0, 1, 0, '', '', NULL, NULL, 'archived', '', '1') ON CONFLICT (hash) DO UPDATE SET first_seen_ledger = CASE WHEN wasm.first_seen_ledger IS NULL THEN NULL ELSE wasm.first_seen_ledger END, size_bytes = CASE WHEN excluded.parse_status = 'archived' THEN wasm.size_bytes ELSE excluded.size_bytes END, has_meta = CASE WHEN excluded.parse_status = 'archived' THEN wasm.has_meta ELSE excluded.has_meta END, has_spec = CASE WHEN excluded.parse_status = 'archived' THEN wasm.has_spec ELSE excluded.has_spec END, sep_entry_count = CASE WHEN excluded.parse_status = 'archived' THEN wasm.sep_entry_count ELSE excluded.sep_entry_count END, meta_json = CASE WHEN excluded.parse_status = 'archived' THEN wasm.meta_json ELSE excluded.meta_json END, functions_json = CASE WHEN excluded.parse_status = 'archived' THEN wasm.functions_json ELSE excluded.functions_json END, interface_version = CASE WHEN excluded.parse_status = 'archived' THEN wasm.interface_version ELSE excluded.interface_version END, interface_prerelease = CASE WHEN excluded.parse_status = 'archived' THEN wasm.interface_prerelease ELSE excluded.interface_prerelease END, parse_error = CASE WHEN excluded.parse_status = 'archived' AND wasm.parse_status <> 'archived' THEN wasm.parse_error ELSE excluded.parse_error END, parser_version = CASE WHEN excluded.parse_status = 'archived' AND wasm.parse_status <> 'archived' THEN wasm.parser_version ELSE excluded.parser_version END, parse_status = CASE WHEN excluded.parse_status = 'archived' AND wasm.parse_status <> 'archived' THEN wasm.parse_status ELSE excluded.parse_status END`, h); err != nil {
				_ = tx.Rollback()
				return reanalyzed, failed, fmt.Errorf("upsert archived %s: %w", h, err)
			}
			failed++ // archived: nothing to match
			continue
		}
		if c.Bytes == nil {
			failed++
			continue
		}
		// writeAnalysis writes the analysis rows; it needs a transaction.
		// Since we're already in a tx, we can call it directly.
		if err := ix.writeAnalysis(ctx, tx, h, c.Bytes, 0); err != nil {
			failed++
			continue
		}
		reanalyzed++
	}

	if err := tx.Commit(); err != nil {
		return reanalyzed, failed, fmt.Errorf("commit refetch: %w", err)
	}

	return reanalyzed, failed, nil
}

// findWasmWithHashChange finds Wasm that have an interface_matches row with a
// rule_file_sha256 that differs from the SHA-256 of the currently loaded rule
// file for the given SEP and ruleset version. Also includes rows where
// rule_file_sha256 is 'unknown' (written before migration 0003).
func (ix *Indexer) findWasmWithHashChange(ctx context.Context, sep int, rulesetVersion string) ([]store.StaleWasm, error) {
	// Compute the current rule file's SHA-256.
	var currentSHA256 string
	data, err := rules.FS.ReadFile(fmt.Sprintf("sep-%04d.json", sep))
	if err == nil {
		h := sha256.Sum256(data)
		currentSHA256 = hex.EncodeToString(h[:])
	}

	// Query for Wasm with matching ruleset_version but different/or unknown SHA-256.
	rows, err := ix.Store.DB.QueryContext(ctx, `
SELECT w.hash, w.has_spec, w.functions_json, w.parse_status
FROM wasm w
JOIN interface_matches im ON im.wasm_hash = w.hash AND im.sep = ?
WHERE im.ruleset_version = ?
  AND (im.rule_file_sha256 != ? OR im.rule_file_sha256 = 'unknown')
ORDER BY w.hash`, sep, rulesetVersion, currentSHA256)
	if err != nil {
		return nil, fmt.Errorf("stale by hash change: %w", err)
	}
	defer func() { _ = rows.Close() }() // read-only cursor
	var out []store.StaleWasm
	for rows.Next() {
		var w store.StaleWasm
		var fns sql.NullString
		if err := rows.Scan(&w.Hash, &w.HasSpec, &fns, &w.ParseStatus); err != nil {
			return nil, fmt.Errorf("stale by hash change: %w", err)
		}
		w.FunctionsJSON = fns.String
		out = append(out, w)
	}
	return out, rows.Err()
}
// refreshVersions resolves matched_version again for every verdict of rf's
// SEP under rf's ruleset version that can carry one, and rewrites the rows
// whose stored value differs, in one transaction. Rows written before
// migration 0010 hold NULL until this runs, and the catalog filter matches
// no NULL row, so the gap claims less rather than more. A release that
// adds a historical rule file can change the newest implemented version
// without changing rf, which only this pass notices.
func (ix *Indexer) refreshVersions(ctx context.Context, rf match.RuleFile) (int, error) {
	if ix.Versions == nil {
		return 0, nil
	}
	// Read before the write transaction: the writable store has one
	// connection.
	rows, err := ix.Store.MatchesForVersions(ctx, rf.SEP, rf.RulesetVersion)
	if err != nil {
		return 0, err
	}
	type change struct{ hash, version string }
	var changes []change
	for _, r := range rows {
		var fns []sepmeta.FnSig
		if err := json.Unmarshal([]byte(r.FunctionsJSON), &fns); err != nil {
			return 0, fmt.Errorf("functions_json of %s: %w", r.Hash, err)
		}
		if v := ix.Versions(rf.SEP, fns); v != r.MatchedVersion {
			changes = append(changes, change{r.Hash, v})
		}
	}
	if len(changes) == 0 {
		return 0, nil
	}
	tx, err := ix.Store.Begin(ctx)
	if err != nil {
		return 0, err
	}
	for _, c := range changes {
		if _, err := tx.SetMatchedVersion(ctx, c.hash, rf.SEP, rf.RulesetVersion, c.version); err != nil {
			_ = tx.Rollback() // the write error is the one to report
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return len(changes), nil
}
