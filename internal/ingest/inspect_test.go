package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/store"
	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
)

// TestInspectMatchesStoredEvidence writes every golden fixture through the
// indexer's own write path, reads it back with store.Wasm (what `sep47idx
// wasm` prints), and requires Inspect to produce the same fields without a
// database.
func TestInspectMatchesStoredEvidence(t *testing.T) {
	fixtures := []string{"token_full_sep.wasm", "token_full_legacy.wasm", "token_partial.wasm", "not_token.wasm", "multi_sep.wasm", "no_meta.wasm", "truncated.wasm"}
	ctx := context.Background()
	ix, s := newIndexer(t, nil)
	rulesets := map[int]string{}
	for _, rf := range ix.Rules {
		rulesets[rf.SEP] = rf.RulesetVersion
	}
	for _, name := range fixtures {
		t.Run(name+" inspect equals indexed detail", func(t *testing.T) {
			code, hash := wasmFixture(t, name)
			tx, err := s.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := ix.writeAnalysis(ctx, tx, hash, code, 7); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			stored, err := s.Wasm(ctx, hash, 1, "", rulesets)
			if err != nil {
				t.Fatal(err)
			}
			covResolver := func(sep int, fns []sepmeta.FnSig) (store.CoverageSummary, []string, bool) {
				for _, rf := range ix.Rules {
					if rf.SEP == sep {
						res := ix.Matcher.Match(fns, rf)
						return store.CoverageSummary{RequiredOK: res.Coverage.RequiredOK, OptionalOK: res.Coverage.OptionalOK, Extra: res.Coverage.Extra}, res.Extra, true
					}
				}
				return store.CoverageSummary{}, nil, false
			}
			if err := s.AnnotateWasmWithCoverage(ctx, &stored, nil, covResolver); err != nil {
				t.Fatal(err)
			}
			got, err := (&Indexer{Rules: ix.Rules, Matcher: ix.Matcher, Limits: ix.Limits, Claims: ix.Claims, Now: ix.Now}).Inspect(ctx, code)
			if err != nil {
				t.Fatal(err)
			}
			want := Evidence{Hash: stored.Hash, Meta: stored.Meta, Claims: stored.Claims, Anomalies: stored.Anomalies, Matches: stored.Matches,
				ParseStatus: stored.ParseStatus, ParseError: stored.ParseError, ParserVersion: stored.ParserVersion,
				InterfaceVersion: stored.InterfaceVersion, InterfacePrerelease: stored.InterfacePrerelease}
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(want)
			if !bytes.Equal(gotJSON, wantJSON) {
				t.Fatalf("inspect drifted from the indexer\n got: %s\nwant: %s", gotJSON, wantJSON)
			}
		})
	}
}

// TestAnalyzeRecordsInterfaceVersion checks that contractenvmetav0 is decoded
// for the fixtures that have it, and that stripping it stores nothing rather
// than protocol 0.
func TestAnalyzeRecordsInterfaceVersion(t *testing.T) {
	ix, _ := newIndexer(t, nil)
	ctx := context.Background()

	code, _ := wasmFixture(t, "token_full_sep.wasm")
	withSection, err := ix.Inspect(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	if withSection.InterfaceVersion == nil || *withSection.InterfaceVersion != 28 {
		t.Fatalf("interface version = %v, want 28", withSection.InterfaceVersion)
	}

	// A module with no sections at all is a valid Wasm and has no
	// contractenvmetav0, which is the case that must stay NULL.
	without, err := ix.Inspect(ctx, []byte{0x00, 'a', 's', 'm', 0x01, 0x00, 0x00, 0x00})
	if err != nil {
		t.Fatal(err)
	}
	if without.InterfaceVersion != nil || without.InterfacePrerelease != nil {
		t.Fatalf("stripped Wasm reported interface version %v / %v, want nil", without.InterfaceVersion, without.InterfacePrerelease)
	}
	if without.ParseStatus != ParseOK {
		t.Fatalf("stripped Wasm parse status = %s (%v)", without.ParseStatus, without.ParseError)
	}
}

func TestInspectRecordsMalformedInput(t *testing.T) {
	ix, _ := newIndexer(t, nil)
	e, err := ix.Inspect(context.Background(), []byte("not wasm"))
	if err != nil {
		t.Fatal(err)
	}
	if e.ParseStatus != ParseError || e.ParseError == nil || len(e.Claims) != 0 || string(e.Meta) != "null" {
		t.Fatalf("%+v", e)
	}
	if len(e.Matches) != len(ix.Rules) {
		t.Fatalf("want one no_spec result per rule file, got %d", len(e.Matches))
	}
	for _, m := range e.Matches {
		if m.Status != "no_spec" {
			t.Fatalf("malformed input matched: %+v", m)
		}
	}
}

// TestInspectAtMatchesInspect verifies that InspectAt produces byte-identical
// Evidence to Inspect for every golden fixture — proving the io.ReaderAt path
// and the []byte path share all decoding and matching logic (issue #234).
func TestInspectAtMatchesInspect(t *testing.T) {
	fixtures := []string{"token_full_sep.wasm", "token_full_legacy.wasm", "token_partial.wasm", "not_token.wasm", "multi_sep.wasm", "no_meta.wasm", "truncated.wasm"}
	ctx := context.Background()
	ix, _ := newIndexer(t, nil)
	for _, name := range fixtures {
		t.Run(name, func(t *testing.T) {
			code, _ := wasmFixture(t, name)

			byteIdx := &Indexer{Rules: ix.Rules, Matcher: ix.Matcher, Limits: ix.Limits, Claims: ix.Claims, Now: ix.Now}
			want, err := byteIdx.Inspect(ctx, code)
			if err != nil {
				t.Fatalf("Inspect: %v", err)
			}

			atIdx := &Indexer{Rules: ix.Rules, Matcher: ix.Matcher, Limits: ix.Limits, Claims: ix.Claims, Now: ix.Now}
			r := bytes.NewReader(code)
			got, err := atIdx.InspectAt(ctx, r, int64(len(code)))
			if err != nil {
				t.Fatalf("InspectAt: %v", err)
			}

			wantJSON, _ := json.Marshal(want)
			gotJSON, _ := json.Marshal(got)
			if !bytes.Equal(wantJSON, gotJSON) {
				t.Fatalf("InspectAt diverged from Inspect\n got: %s\nwant: %s", gotJSON, wantJSON)
			}
		})
	}
}
