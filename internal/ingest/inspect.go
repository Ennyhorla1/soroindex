package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"

	"github.com/Soroban-CII/soroindex/internal/claims"
	"github.com/Soroban-CII/soroindex/internal/match"
	"github.com/Soroban-CII/soroindex/internal/store"
	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
)

// Evidence is what `sep47idx wasm` shows about one Wasm's code, built from a
// local file instead of the database. Field names and order follow
// store.WasmDetail, so `inspect --json` and `wasm --json` agree field for
// field on the parts that come from the code itself. Live users and the
// indexed ledger are not part of it: a local file has neither.
type Evidence struct {
	Hash          string              `json:"wasm_hash"`
	Meta          json.RawMessage     `json:"meta"`
	Claims        []store.WasmClaim   `json:"claims"`
	Anomalies     []store.WasmAnomaly `json:"anomalies"`
	Matches       []store.WasmMatch   `json:"interface_matches"`
	ParseStatus   string              `json:"parse_status"`
	ParseError    *string             `json:"parse_error"`
	ParserVersion string              `json:"parser_version"`
	// InterfaceVersion is from contractenvmetav0, as in store.WasmDetail.
	InterfaceVersion    *uint32 `json:"interface_version"`
	InterfacePrerelease *uint32 `json:"interface_prerelease"`
}

// Inspect analyzes code the way the indexer does and returns the rows it
// would store, in the order the store reads them back. It needs no
// database and no RPC. Malformed Wasm is recorded in ParseStatus, as the
// indexer records it, and is not an error.
func (ix *Indexer) Inspect(ctx context.Context, code []byte) (Evidence, error) {
	sum := sha256.Sum256(code)
	hash := hex.EncodeToString(sum[:])
	a, err := ix.analyze(ctx, hash, code, 0)
	if err != nil {
		return Evidence{}, err
	}
	e := Evidence{Hash: hash, Meta: json.RawMessage("null"), Claims: []store.WasmClaim{}, Anomalies: []store.WasmAnomaly{}, Matches: []store.WasmMatch{},
		ParseStatus: a.wasm.ParseStatus, ParserVersion: a.wasm.ParserVersion,
		InterfaceVersion: a.wasm.InterfaceVersion, InterfacePrerelease: a.wasm.InterfacePrerelease}
	if a.wasm.MetaJSON != "" {
		if !json.Valid([]byte(a.wasm.MetaJSON)) {
			return Evidence{}, errors.New("inspect: metadata did not encode as JSON")
		}
		e.Meta = json.RawMessage(a.wasm.MetaJSON)
	}
	if a.wasm.ParseError != "" {
		msg := a.wasm.ParseError
		e.ParseError = &msg
	}

	// wasm_claims keys on (sep, source) and a later row replaces an earlier
	// one; the store reads them ordered by sep, then source.
	type claimKey struct {
		sep    int
		source string
	}
	claimsByKey := map[claimKey]store.WasmClaim{}
	for source, rows := range a.claims {
		for _, c := range rows {
			wc := store.WasmClaim{SEP: c.SEP, Source: source, RawToken: c.RawToken}
			if c.Anomaly != "" {
				anomaly := c.Anomaly
				wc.Anomaly = &anomaly
			}
			claimsByKey[claimKey{c.SEP, source}] = wc
		}
	}
	for _, c := range claimsByKey {
		e.Claims = append(e.Claims, c)
	}
	sort.Slice(e.Claims, func(i, j int) bool {
		if e.Claims[i].SEP != e.Claims[j].SEP {
			return e.Claims[i].SEP < e.Claims[j].SEP
		}
		return e.Claims[i].Source < e.Claims[j].Source
	})

	// parse_anomalies keys on raw_token and keeps the first row; the store
	// reads them ordered by raw_token.
	seen := map[string]bool{}
	for _, an := range a.anomalies {
		if seen[an.RawToken] {
			continue
		}
		seen[an.RawToken] = true
		e.Anomalies = append(e.Anomalies, store.WasmAnomaly(an))
	}
	sort.Slice(e.Anomalies, func(i, j int) bool { return e.Anomalies[i].RawToken < e.Anomalies[j].RawToken })

	var fns []sepmeta.FnSig
	haveFns := a.wasm.FunctionsJSON != "" && json.Unmarshal([]byte(a.wasm.FunctionsJSON), &fns) == nil
	ruleMap := map[int]match.RuleFile{}
	for _, rf := range ix.Rules {
		ruleMap[rf.SEP] = rf
	}
	for _, m := range a.matches {
		wm := store.WasmMatch{SEP: m.SEP, RulesetVersion: m.RulesetVersion, Status: m.Status, OKCount: m.OKCount,
			Missing: json.RawMessage(m.MissingJSON), Mismatched: json.RawMessage(m.MismatchedJSON), MatchedVariants: json.RawMessage(m.MatchedVariantsJSON)}
		if haveFns && m.Status != "no_spec" {
			if ix.Versions != nil {
				if v := ix.Versions(m.SEP, fns); v != "" {
					wm.MatchedVersion = &v
				}
			}
			if rf, ok := ruleMap[m.SEP]; ok {
				res := ix.Matcher.Match(fns, rf)
				wm.Extra = res.Extra
				wm.Coverage = &store.CoverageSummary{
					RequiredOK: res.Coverage.RequiredOK,
					OptionalOK: res.Coverage.OptionalOK,
					Extra:      res.Coverage.Extra,
				}
			}
		}
		e.Matches = append(e.Matches, wm)
	}
	sort.SliceStable(e.Matches, func(i, j int) bool { return e.Matches[i].SEP < e.Matches[j].SEP })
	return e, nil
}

// InspectAt analyzes a Wasm file through an io.ReaderAt without loading the
// whole module into memory.  It computes the SHA-256 hash by streaming the
// file once, then uses ReadCustomSectionsAt to read only the custom sections
// (meta, spec, envmeta), so peak memory is proportional to those payloads
// rather than to the full module size.
//
// The result is byte-identical to what Inspect would return for the same
// bytes: the two paths share all decoding and matching logic, so golden
// fixtures, API responses, and CLI output are unaffected.
//
// Fetch-path note: when the input is already a decoded RPC buffer ([]byte),
// bytes.NewReader implements io.ReaderAt but does not reduce peak memory
// because the bytes are already allocated.  InspectAt helps only when the
// source is a file or another seekable handle.
func (ix *Indexer) InspectAt(ctx context.Context, r io.ReaderAt, size int64) (Evidence, error) {
	if err := ctx.Err(); err != nil {
		return Evidence{}, err
	}
	// Stream the whole file once to compute the SHA-256 hash.
	sr := io.NewSectionReader(r, 0, size)
	hh := sha256.New()
	if _, err := io.Copy(hh, sr); err != nil {
		return Evidence{}, fmt.Errorf("hash file: %w", err)
	}
	hash := hex.EncodeToString(hh.Sum(nil))

	// ReadCustomSectionsAt reads only the requested payloads; the rest of
	// the module is never loaded into memory.
	wr := AnalyzeAt(hash, r, size, ix.Rules, ix.Matcher, ix.Limits)

	// Build MetaJSON from the same io.ReaderAt instead of from code bytes.
	mj, err := metaJSONAt(r, size, ix.Limits)
	if err != nil {
		return Evidence{}, err
	}

	// Build the Evidence the same way Inspect does, but from WasmResult
	// and the ReaderAt-based MetaJSON rather than from an analysis struct.
	return ix.evidenceFromWasmResult(hash, wr, mj)
}

// metaJSONAt computes the MetaJSON string using ReadCustomSectionsAt, so it
// never needs to hold the whole Wasm in memory.
func metaJSONAt(r io.ReaderAt, size int64, lim sepmeta.Limits) (string, error) {
	secs, err := sepmeta.ReadCustomSectionsAt(r, size, []string{sepmeta.SectionMeta}, lim)
	if err != nil {
		return "", nil // parse error was already recorded by AnalyzeAt
	}
	meta, ok := secs[sepmeta.SectionMeta]
	if !ok {
		return "", nil
	}
	return metaJSONFromSection(meta, lim)
}

// evidenceFromWasmResult builds an Evidence from an already-computed
// WasmResult and its MetaJSON.  This is used by InspectAt to avoid a
// second full read of the module.
func (ix *Indexer) evidenceFromWasmResult(hash string, wr WasmResult, metaJSON string) (Evidence, error) {
	e := Evidence{
		Hash: hash, Meta: json.RawMessage("null"),
		Claims: []store.WasmClaim{}, Anomalies: []store.WasmAnomaly{}, Matches: []store.WasmMatch{},
		ParseStatus: wr.ParseStatus, ParserVersion: sepmeta.ParserVersion,
	}
	if wr.ParseError != "" {
		msg := wr.ParseError
		e.ParseError = &msg
	}
	if wr.EnvMeta != nil {
		v, p := wr.EnvMeta.Protocol, wr.EnvMeta.PreRelease
		e.InterfaceVersion, e.InterfacePrerelease = &v, &p
	}
	if metaJSON != "" {
		if !json.Valid([]byte(metaJSON)) {
			return Evidence{}, errors.New("inspectAt: metadata did not encode as JSON")
		}
		e.Meta = json.RawMessage(metaJSON)
	}

	// Claims: use the parsed claims from WasmResult, same as SEP47MetaSource.
	type claimKey struct {
		sep    int
		source string
	}
	claimsByKey := map[claimKey]store.WasmClaim{}
	for _, t := range wr.Claims.Tokens {
		if !t.Accepted {
			continue
		}
		key := claimKey{t.SEP, claims.SEP47MetaSourceName}
		if _, dup := claimsByKey[key]; !dup {
			claimsByKey[key] = store.WasmClaim{SEP: t.SEP, Source: claims.SEP47MetaSourceName, RawToken: t.Raw}
		}
	}
	for _, c := range claimsByKey {
		e.Claims = append(e.Claims, c)
	}
	sort.Slice(e.Claims, func(i, j int) bool {
		if e.Claims[i].SEP != e.Claims[j].SEP {
			return e.Claims[i].SEP < e.Claims[j].SEP
		}
		return e.Claims[i].Source < e.Claims[j].Source
	})

	// Anomalies from tokens that were not accepted.
	seen := map[string]bool{}
	for _, t := range wr.Claims.Tokens {
		if !t.Accepted && t.Anomaly != "" && !seen[t.Raw] {
			seen[t.Raw] = true
			e.Anomalies = append(e.Anomalies, store.WasmAnomaly{RawToken: t.Raw, Anomaly: t.Anomaly})
		}
	}
	sort.Slice(e.Anomalies, func(i, j int) bool { return e.Anomalies[i].RawToken < e.Anomalies[j].RawToken })

	// Matches from WasmResult.
	var fns []sepmeta.FnSig
	haveFns := len(wr.Functions) > 0
	if haveFns {
		fns = wr.Functions
	}
	ruleMap := map[int]match.RuleFile{}
	for _, rf := range ix.Rules {
		ruleMap[rf.SEP] = rf
	}
	for _, m := range wr.Matches {
		missingJSON, _ := json.Marshal(m.Missing)
		mismatchJSON, _ := json.Marshal(m.Mismatched)
		variantsJSON, _ := json.Marshal(m.MatchedVariants)
		wm := store.WasmMatch{
			SEP: m.SEP, RulesetVersion: m.RulesetVersion, Status: string(m.Status), OKCount: m.OKCount,
			Missing: json.RawMessage(missingJSON), Mismatched: json.RawMessage(mismatchJSON),
			MatchedVariants: json.RawMessage(variantsJSON),
		}
		if haveFns && m.Status != "no_spec" {
			if ix.Versions != nil {
				if v := ix.Versions(m.SEP, fns); v != "" {
					wm.MatchedVersion = &v
				}
			}
			if rf, ok := ruleMap[m.SEP]; ok {
				res := ix.Matcher.Match(fns, rf)
				wm.Extra = res.Extra
				wm.Coverage = &store.CoverageSummary{
					RequiredOK: res.Coverage.RequiredOK,
					OptionalOK: res.Coverage.OptionalOK,
					Extra:      res.Coverage.Extra,
				}
			}
		}
		e.Matches = append(e.Matches, wm)
	}
	sort.SliceStable(e.Matches, func(i, j int) bool { return e.Matches[i].SEP < e.Matches[j].SEP })
	return e, nil
}
