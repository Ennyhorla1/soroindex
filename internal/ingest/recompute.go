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
//
// With Versions set, it then resolves matched_version again for every
// verdict under the loaded ruleset versions and rewrites the ones that
// differ (see refreshVersions). It reads stored signatures only; it never
// changes a status.
func (ix *Indexer) Recompute(ctx context.Context) (RecomputeStats, error) {
	var st RecomputeStats
	for _, rf := range ix.Rules {
		var stale2 []store.StaleWasm
		// A Wasm can be stale both by version and by rule file hash; match it
		// once per rule file. The set is per rule file because each SEP's row
		// is separate: a Wasm recomputed for one SEP is still stale for the
		// next one whose version moved.
		seen := map[string]bool{}

		// Find Wasm that lack a match row for the current ruleset version.
		// Or match rows where the rule file threshold has changed (implicitly recomputed by re-evaluation).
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
  AND (im.rule_file_sha256 != ? OR im.rule_file_sha256 = 'unknown' OR im.effective_threshold != (SELECT partial_threshold FROM rule_files WHERE sep = ?)) 
ORDER BY w.hash`, sep, rulesetVersion, currentSHA256, sep)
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
