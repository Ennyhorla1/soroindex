package ingest

import (
	"errors"
	"io"

	"github.com/Soroban-CII/soroindex/internal/match"
	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
)

// ParseStatus values match the wasm.parse_status column (CLAUDE.md §5.8).
const (
	ParseOK       = "ok"       // every section present decoded fully
	ParsePartial  = "partial"  // a section decoded only in part
	ParseError    = "error"    // the module could not be read at all
	ParseArchived = "archived" // the code entry is missing or archived; not fetched
)

// WasmResult is everything the indexer and phase0 learn from one Wasm. Both
// use this one analysis, so the stored data and the adoption report cannot
// disagree about what a Wasm declares or matches.
type WasmResult struct {
	Hash        string
	Size        int
	ParseStatus string
	ParseError  string
	HasMeta     bool
	HasSpec     bool
	// EnvMeta is the interface version from contractenvmetav0, or nil when
	// the section is absent or unreadable.
	EnvMeta *sepmeta.EnvMeta
	Claims  sepmeta.SEPClaims
	// Functions are the spec functions the module also exports. A spec entry
	// with no export is not here, so the matcher never credits it; see
	// SpecNotExported. nil without a spec section.
	Functions []sepmeta.FnSig
	// SpecNotExported lists spec functions the module does not export, and
	// ExportedNotInSpec lists function exports with no spec entry (both
	// sorted). Both are nil when there is no spec section or the export
	// section could not be read; ExportsChecked says which.
	SpecNotExported   []string
	ExportedNotInSpec []string
	// ExportsChecked is true when the export section was read and the spec
	// was cross-checked against it.
	ExportsChecked bool
	Matches        []match.Result // one per rule file, in rule order
}

// Analyze parses one Wasm and matches it against every rule file. Malformed
// input is recorded in the result, never returned as an error: one bad
// contract must not stop a census or a sync. It parses bytes only.
func Analyze(hash string, code []byte, rules []match.RuleFile, m match.Matcher, lim sepmeta.Limits) WasmResult {
	r := WasmResult{Hash: hash, Size: len(code), ParseStatus: ParseOK, Claims: sepmeta.ParseSEP47(nil, sepmeta.Lenient)}
	secs, err := sepmeta.ReadCustomSections(code, []string{sepmeta.SectionMeta, sepmeta.SectionSpec, sepmeta.SectionEnvMeta}, lim)
	if err != nil {
		r.ParseStatus, r.ParseError = ParseError, err.Error()
		for _, rf := range rules {
			r.Matches = append(r.Matches, match.NoSpec(rf))
		}
		return r
	}
	var errs []error
	if meta, ok := secs[sepmeta.SectionMeta]; ok {
		r.HasMeta = true
		entries, err := sepmeta.DecodeMeta(meta, lim)
		if err != nil {
			errs = append(errs, err)
		}
		// Entries decoded before an error still count: the declaration is
		// what the contract says, and the anomaly is recorded alongside.
		r.Claims = sepmeta.ParseSEP47(entries, sepmeta.Lenient)
	}
	if env, ok := secs[sepmeta.SectionEnvMeta]; ok {
		if em, err := sepmeta.DecodeEnvMeta(env, lim); err != nil {
			errs = append(errs, err)
		} else {
			r.EnvMeta = &em
		}
	}
	var fns []sepmeta.FnSig
	if spec, ok := secs[sepmeta.SectionSpec]; ok {
		r.HasSpec = true
		entries, err := sepmeta.DecodeSpec(spec, lim)
		if err != nil {
			errs = append(errs, err)
		}
		fns = sepmeta.Functions(entries)
		// Cross-check the spec against the export section. A spec function the
		// module does not export is dropped before matching, because the
		// inferred tier must not count what the contract cannot serve. If the
		// export section cannot be read the spec is kept whole and the failure
		// is recorded as a partial parse, since nothing proves the spec wrong.
		if exports, err := sepmeta.ReadExports(code, lim); err != nil {
			errs = append(errs, err)
		} else {
			d := sepmeta.DiffSpecExports(fns, exports)
			r.SpecNotExported, r.ExportedNotInSpec, r.ExportsChecked = d.SpecNotExported, d.ExportedNotInSpec, true
			fns = sepmeta.ExportedOnly(fns, exports)
		}
		r.Functions = fns
	}
	for _, rf := range rules {
		if !r.HasSpec {
			r.Matches = append(r.Matches, match.NoSpec(rf))
			continue
		}
		r.Matches = append(r.Matches, m.Match(fns, rf))
	}
	if len(errs) > 0 {
		r.ParseStatus, r.ParseError = ParsePartial, errors.Join(errs...).Error()
	}
	return r
}

// AnalyzeAt parses one Wasm through an io.ReaderAt — such as an *os.File —
// without loading the whole module into memory.  It is otherwise identical to
// Analyze: same parse logic, same error handling, same WasmResult shape.
// size must equal the number of bytes the reader exposes.
func AnalyzeAt(hash string, r io.ReaderAt, size int64, rules []match.RuleFile, m match.Matcher, lim sepmeta.Limits) WasmResult {
	res := WasmResult{Hash: hash, Size: int(size), ParseStatus: ParseOK, Claims: sepmeta.ParseSEP47(nil, sepmeta.Lenient)}
	secs, err := sepmeta.ReadCustomSectionsAt(r, size, []string{sepmeta.SectionMeta, sepmeta.SectionSpec, sepmeta.SectionEnvMeta}, lim)
	if err != nil {
		res.ParseStatus, res.ParseError = ParseError, err.Error()
		for _, rf := range rules {
			res.Matches = append(res.Matches, match.NoSpec(rf))
		}
		return res
	}
	var errs []error
	if meta, ok := secs[sepmeta.SectionMeta]; ok {
		res.HasMeta = true
		entries, err := sepmeta.DecodeMeta(meta, lim)
		if err != nil {
			errs = append(errs, err)
		}
		res.Claims = sepmeta.ParseSEP47(entries, sepmeta.Lenient)
	}
	if env, ok := secs[sepmeta.SectionEnvMeta]; ok {
		if em, err := sepmeta.DecodeEnvMeta(env, lim); err != nil {
			errs = append(errs, err)
		} else {
			res.EnvMeta = &em
		}
	}
	var fns []sepmeta.FnSig
	if spec, ok := secs[sepmeta.SectionSpec]; ok {
		res.HasSpec = true
		entries, err := sepmeta.DecodeSpec(spec, lim)
		if err != nil {
			errs = append(errs, err)
		}
		fns = sepmeta.Functions(entries)
		res.Functions = fns
	}
	for _, rf := range rules {
		if !res.HasSpec {
			res.Matches = append(res.Matches, match.NoSpec(rf))
			continue
		}
		res.Matches = append(res.Matches, m.Match(fns, rf))
	}
	if len(errs) > 0 {
		res.ParseStatus, res.ParseError = ParsePartial, errors.Join(errs...).Error()
	}
	return res
}

// Archived is the result for a Wasm whose code could not be fetched.
func Archived(hash string, rules []match.RuleFile) WasmResult {
	r := WasmResult{Hash: hash, ParseStatus: ParseArchived, Claims: sepmeta.ParseSEP47(nil, sepmeta.Lenient)}
	for _, rf := range rules {
		r.Matches = append(r.Matches, match.NoSpec(rf))
	}
	return r
}

// MatchFor returns the result for one SEP, or false if no rule file covers it.
func (w WasmResult) MatchFor(sep int) (match.Result, bool) {
	for _, m := range w.Matches {
		if m.SEP == sep {
			return m, true
		}
	}
	return match.Result{}, false
}

// Declares reports whether the Wasm's meta declares sep.
func (w WasmResult) Declares(sep int) bool {
	for _, s := range w.Claims.SEPs {
		if s == sep {
			return true
		}
	}
	return false
}
