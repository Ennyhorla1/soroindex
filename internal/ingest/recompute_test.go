package ingest

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/match"
	"github.com/Soroban-CII/soroindex/internal/store"
	"github.com/Soroban-CII/soroindex/rules"
)

// TestRecomputeOnlyStaleRows is the step 22 test: bumping ruleset_version
// recomputes only the rows whose stored version differs, from
// functions_json, with no RPC calls.
func TestRecomputeOnlyStaleRows(t *testing.T) {
	ctx := context.Background()
	fullCode, full := wasmFixture(t, "token_full_sep.wasm")
	partialCode, partial := wasmFixture(t, "token_partial.wasm")
	f := &entryRPC{t: t, latest: 100, code: map[string][]byte{full: fullCode, partial: partialCode}}
	ix, s := newIndexer(t, f)

	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ix.EnsureWasm(ctx, tx, []string{full, partial}, 1); err != nil {
		t.Fatal(err)
	}
	// Two Wasm rows with no spec and no functions: one parsed, one never parsed.
	if err := tx.UpsertWasm(ctx, store.WasmRow{Hash: strings.Repeat("aa", 32), ParseStatus: "ok", ParserVersion: "1"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.UpsertWasm(ctx, store.WasmRow{Hash: strings.Repeat("bb", 32), ParseStatus: "archived", ParserVersion: "1"}); err != nil {
		t.Fatal(err)
	}
	// One Wasm analyzed "before migration 0002": a spec but no functions_json.
	if err := tx.UpsertWasm(ctx, store.WasmRow{Hash: strings.Repeat("cc", 32), HasSpec: true, ParseStatus: "ok", ParserVersion: "1"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	callsAfterFetch := f.calls

	// Bump the SEP-41 ruleset version and make the bump change an outcome: the
	// new rules drop burn_from, so token_full_sep matches 9 of 9.
	var bumped match.RuleFile
	for _, r := range ix.Rules {
		if r.SEP == 41 {
			bumped = r
			break
		}
	}
	if bumped.SEP != 41 {
		t.Fatal("no SEP-41 rule in ix.Rules")
	}
	bumped.RulesetVersion = "sep41-v0.5.2-r1"
	var req []match.FnRule
	for _, r := range bumped.Required {
		if r.Fn == "burn_from" {
			continue
		}
		req = append(req, r)
	}
	bumped.Required = req
	ix.Rules = []match.RuleFile{bumped}

	// partial already has a row under the new version with the current rule file
	// SHA-256: it must not be recomputed.
	sep41Data, err := rules.FS.ReadFile("sep-0041.json")
	if err != nil {
		t.Fatalf("read sep-0041.json: %v", err)
	}
	h := sha256.Sum256(sep41Data)
	sep41SHA256 := hex.EncodeToString(h[:])
	pre := `INSERT INTO interface_matches (wasm_hash, sep, ruleset_version, status, ok_count, missing_json, mismatched_json, matched_variants_json, computed_at, rule_file_sha256)
		VALUES (?, 41, 'sep41-v0.5.2-r1', 'mismatch', 0, '[]', '[]', '{}', '2000-01-01T00:00:00Z', ?)`
	if _, err := s.DB.Exec(pre, partial, sep41SHA256); err != nil {
		t.Fatal(err)
	}

	st, err := ix.Recompute(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	want := RecomputeStats{Recomputed: 1, NoSpec: 1, NeedsRefetch: 1, NeverParsed: 1}
	if st != want {
		t.Fatalf("stats = %+v, want %+v", st, want)
	}
	if f.calls != callsAfterFetch {
		t.Fatalf("recompute made %d RPC calls", f.calls-callsAfterFetch)
	}
	var status, missing string
	var ok int
	if err := s.DB.QueryRow(`SELECT status, ok_count, missing_json FROM interface_matches WHERE wasm_hash = ? AND ruleset_version = 'sep41-v0.5.2-r1'`, full).Scan(&status, &ok, &missing); err != nil {
		t.Fatal(err)
	}
	if status != "match" || ok != 9 || missing != "[]" {
		t.Fatalf("full under new rules = %s %d %s, want match 9/9", status, ok, missing)
	}
	var computedAt string
	if err := s.DB.QueryRow(`SELECT computed_at FROM interface_matches WHERE wasm_hash = ? AND ruleset_version = 'sep41-v0.5.2-r1'`, partial).Scan(&computedAt); err != nil || computedAt != "2000-01-01T00:00:00Z" {
		t.Fatalf("an up-to-date row was recomputed: computed_at %q, %v", computedAt, err)
	}
	var old int
	if err := s.DB.QueryRow(`SELECT count(*) FROM interface_matches WHERE ruleset_version = 'sep41-v0.5.2'`).Scan(&old); err != nil || old != 2 {
		t.Fatalf("rows under the old version = %d, %v; history must be kept", old, err)
	}
	if v, _ := s.State(ctx, store.KeyRulesetVersions); v != "sep41-v0.5.2-r1" {
		t.Fatalf("ruleset_versions = %q", v)
	}
	st2, err := ix.Recompute(ctx, false)
	if err != nil || st2.Recomputed != 0 || st2.NoSpec != 0 {
		t.Fatalf("second recompute did work: %+v, %v", st2, err)
	}
}

func TestFunctionsJSONWrittenAndKeptOnArchival(t *testing.T) {
	ctx := context.Background()
	code, h := wasmFixture(t, "not_token.wasm")
	f := &entryRPC{t: t, latest: 100, code: map[string][]byte{h: code}}
	ix, s := newIndexer(t, f)
	tx, _ := s.Begin(ctx)
	if _, err := ix.EnsureWasm(ctx, tx, []string{h}, 1); err != nil {
		t.Fatal(err)
	}
	if err := tx.UpsertWasm(ctx, store.WasmRow{Hash: h, ParseStatus: ParseArchived, ParserVersion: "1"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := s.DB.QueryRow(`SELECT functions_json FROM wasm WHERE hash = ?`, h).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var fns []struct{ Name string }
	if err := json.Unmarshal([]byte(raw), &fns); err != nil || len(fns) != 3 {
		t.Fatalf("functions_json = %s (%v), want not_token's 3 functions kept after archival", raw, err)
	}
}

// TestRecomputePicksUpSEP50And56EventRules is #320's check that bumping the
// TestRecomputeRefetchesPre0002 verifies that --refetch-functions fetches Wasm with a spec
// but no stored functions_json (analyzed before migration 0002), re-analyzes them, and
// stores the new functions_json in the database.
func TestRecomputeRefetchesPre0002(t *testing.T) {
	ctx := context.Background()
	fullCode, full := wasmFixture(t, "token_full_sep.wasm")
	f := &entryRPC{t: t, latest: 100, code: map[string][]byte{full: fullCode}}
	ix, s := newIndexer(t, f)

	// Seed a Wasm with a spec but no functions_json (analyzed before migration 0002).
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.UpsertWasm(ctx, store.WasmRow{Hash: full, HasSpec: true, ParseStatus: "ok", ParserVersion: "1"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Run --recompute with --refetch-functions: it should fetch, re-analyze, and store functions_json.
	_, err = ix.Recompute(ctx, true) // true = refetch
	if err != nil {
		t.Fatal(err)
	}

	// Verify functions_json was stored after re-analysis.
	var fn2 string
	if err := s.DB.QueryRow(`SELECT functions_json FROM wasm WHERE hash = ?`, full).Scan(&fn2); err != nil {
		t.Fatal(err)
	}
	var fns []struct{ Name string }
	if err := json.Unmarshal([]byte(fn2), &fns); err != nil || len(fns) == 0 {
		t.Fatalf("expected functions stored after refetch, got %q (%v)", fn2, err)
	}

	// Verify interface_matches was updated.
	var status string
	var ok int
	if err := s.DB.QueryRow(`SELECT status, ok_count FROM interface_matches WHERE wasm_hash = ? AND sep = 41`, full).Scan(&status, &ok); err != nil {
		t.Fatal(err)
	}
	if status != "match" || ok != 10 {
		t.Fatalf("expected status match 10/10, got %s %d", status, ok)
	}

	// Run again with refetch=false: should not re-fetch.
	st2, err := ix.Recompute(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if st2.NeedsRefetch != 0 {
		t.Fatalf("second recompute should have NeedsRefetch=0, got %+v", st2)
	}
}

// SEP-50 and SEP-56 rule files (events added, ruleset_version bumped)
// recomputes every stored Wasm under both new versions in one run. Two rule
// files moving at once is the case that matters: a Wasm recomputed for one
// SEP must still be recomputed for the other.
func TestRecomputePicksUpSEP50And56EventRules(t *testing.T) {
	ctx := context.Background()
	nftCode, nft := wasmFixture(t, "nft_sep50.wasm")
	vaultCode, vault := wasmFixture(t, "vault_sep56.wasm")
	f := &entryRPC{t: t, latest: 100, code: map[string][]byte{nft: nftCode, vault: vaultCode}}
	ix, s := newIndexer(t, f)
	current := ix.Rules

	// Index both Wasm under the versions shipped before #320.
	before := map[int]string{50: "sep50-v0.1.0", 56: "sep56-v0.1.2"}
	after := map[int]string{}
	var old []match.RuleFile
	for _, r := range current {
		if v, ok := before[r.SEP]; ok {
			after[r.SEP] = r.RulesetVersion
			r.RulesetVersion = v
		}
		old = append(old, r)
	}
	if after[50] != "sep50-v0.2.0" || after[56] != "sep56-v0.1.2-r1" {
		t.Fatalf("rule files carry %v, want sep50-v0.2.0 and sep56-v0.1.2-r1", after)
	}
	ix.Rules = old
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ix.EnsureWasm(ctx, tx, []string{nft, vault}, 1); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	calls := f.calls

	ix.Rules = current
	st, err := ix.Recompute(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.Recomputed != 4 {
		t.Fatalf("recomputed %d (Wasm, SEP) pairs, want 4: both Wasm under both bumped rule files (%+v)", st.Recomputed, st)
	}
	if f.calls != calls {
		t.Fatalf("recompute made %d RPC calls", f.calls-calls)
	}
	for _, sep := range []int{50, 56} {
		for _, hash := range []string{nft, vault} {
			var n int
			if err := s.DB.QueryRow(`SELECT count(*) FROM interface_matches WHERE wasm_hash = ? AND sep = ? AND ruleset_version = ?`, hash, sep, after[sep]).Scan(&n); err != nil || n != 1 {
				t.Errorf("SEP-%d rows for %s under %s = %d, %v; want 1", sep, hash[:8], after[sep], n, err)
			}
			if err := s.DB.QueryRow(`SELECT count(*) FROM interface_matches WHERE wasm_hash = ? AND sep = ? AND ruleset_version = ?`, hash, sep, before[sep]).Scan(&n); err != nil || n != 1 {
				t.Errorf("SEP-%d rows for %s under %s = %d, %v; history must be kept", sep, hash[:8], before[sep], n, err)
			}
		}
	}
	// The vault's SEP-56 functions still match under the new version.
	var status string
	if err := s.DB.QueryRow(`SELECT status FROM interface_matches WHERE wasm_hash = ? AND sep = 56 AND ruleset_version = 'sep56-v0.1.2-r1'`, vault).Scan(&status); err != nil || status != "match" {
		t.Fatalf("vault SEP-56 status under r1 = %q, %v; want match", status, err)
	}
	st2, err := ix.Recompute(ctx, false)
	if err != nil || st2.Recomputed != 0 {
		t.Fatalf("second recompute did work: %+v, %v", st2, err)
	}
}

// storedVersions reads interface_matches.matched_version for each hash's
// SEP-41 verdict under the current ruleset; "NULL" stands for NULL.
func storedVersions(t *testing.T, s *store.Store, hashes ...string) []string {
	t.Helper()
	out := make([]string, 0, len(hashes))
	for _, h := range hashes {
		var v sql.NullString
		if err := s.DB.QueryRow(`SELECT matched_version FROM interface_matches WHERE wasm_hash = ? AND sep = 41 AND ruleset_version = 'sep41-v0.5.2'`, h).Scan(&v); err != nil {
			t.Fatalf("verdict of %s: %v", h, err)
		}
		if !v.Valid {
			out = append(out, "NULL")
			continue
		}
		out = append(out, v.String)
	}
	return out
}

// TestMatchedVersionStoredWithEachVerdict is #276's write path: every
// verdict carries the newest SEP-41 version its Wasm implements, as
// match.Versions.Highest resolves it for the API. token_full_sep takes
// MuxedAddress (v0.5.2), token_full_legacy takes Address (v0.3.0), and
// token_partial implements no version. Without Versions nothing is stored.
func TestMatchedVersionStoredWithEachVerdict(t *testing.T) {
	ctx := context.Background()
	fullCode, full := wasmFixture(t, "token_full_sep.wasm")
	legacyCode, legacy := wasmFixture(t, "token_full_legacy.wasm")
	partialCode, partial := wasmFixture(t, "token_partial.wasm")
	code := map[string][]byte{full: fullCode, legacy: legacyCode, partial: partialCode}

	for _, tt := range []struct {
		name     string
		versions bool
		want     []string
	}{
		{"with versions", true, []string{"sep41-v0.5.2", "sep41-v0.3.0", "NULL"}},
		{"without versions", false, []string{"NULL", "NULL", "NULL"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ix, s := newIndexer(t, &entryRPC{t: t, latest: 100, code: code})
			if tt.versions {
				ix.Versions = shippedVersions(t).Highest
			}
			tx, err := s.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ix.EnsureWasm(ctx, tx, []string{full, legacy, partial}, 1); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if got := storedVersions(t, s, full, legacy, partial); !slices.Equal(got, tt.want) {
				t.Errorf("matched_version = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestRecomputeRefreshesMatchedVersions is #276's backfill: rows written
// before migration 0010 hold NULL, and a release that adds a historical
// rule file can change the newest version under an unchanged current
// ruleset. --recompute resolves every current verdict again from
// functions_json, rewrites only the rows that differ, and makes no RPC call.
func TestRecomputeRefreshesMatchedVersions(t *testing.T) {
	ctx := context.Background()
	fullCode, full := wasmFixture(t, "token_full_sep.wasm")
	legacyCode, legacy := wasmFixture(t, "token_full_legacy.wasm")
	partialCode, partial := wasmFixture(t, "token_partial.wasm")
	f := &entryRPC{t: t, latest: 100, code: map[string][]byte{full: fullCode, legacy: legacyCode, partial: partialCode}}
	ix, s := newIndexer(t, f)
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ix.EnsureWasm(ctx, tx, []string{full, legacy, partial}, 1); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	calls := f.calls
	// The indexer above had no versions, as rows written before 0010 did;
	// then one row is given an outdated value.
	if _, err := s.DB.Exec(`UPDATE interface_matches SET matched_version = 'sep41-v0.1.0' WHERE wasm_hash = ? AND sep = 41`, legacy); err != nil {
		t.Fatal(err)
	}

	st, err := ix.Recompute(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if st.VersionsRefreshed != 0 {
		t.Errorf("without versions, refreshed = %d, want 0", st.VersionsRefreshed)
	}
	if got := storedVersions(t, s, full, legacy, partial); !slices.Equal(got, []string{"NULL", "sep41-v0.1.0", "NULL"}) {
		t.Errorf("without versions, stored values changed: %v", got)
	}

	ix.Versions = shippedVersions(t).Highest
	st, err = ix.Recompute(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := (RecomputeStats{VersionsRefreshed: 2}); st != want {
		t.Errorf("stats = %+v, want %+v: only the NULL full token and the outdated legacy token change", st, want)
	}
	if got := storedVersions(t, s, full, legacy, partial); !slices.Equal(got, []string{"sep41-v0.5.2", "sep41-v0.3.0", "NULL"}) {
		t.Errorf("matched_version after recompute = %v", got)
	}
	if f.calls != calls {
		t.Errorf("recompute made %d RPC calls", f.calls-calls)
	}
	if st, err := ix.Recompute(ctx, false); err != nil || st.VersionsRefreshed != 0 {
		t.Errorf("second recompute = %+v, %v; want nothing left to refresh", st, err)
	}
}

func shippedVersions(t *testing.T) match.Versions {
	t.Helper()
	cur, err := match.LoadRules(rules.FS)
	if err != nil {
		t.Fatal(err)
	}
	v, err := match.LoadVersions(rules.FS, cur)
	if err != nil {
		t.Fatal(err)
	}
	return v
}
