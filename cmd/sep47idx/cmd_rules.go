package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Soroban-CII/soroindex/internal/claims"
	"github.com/Soroban-CII/soroindex/internal/clierr"
	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/ingest"
	"github.com/Soroban-CII/soroindex/internal/match"
	"github.com/Soroban-CII/soroindex/internal/store"
	"github.com/Soroban-CII/soroindex/rules"
)

func init() {
	commands["rules"] = command{
		summary:   "list, check and try rule files: rules list | check FILE | try FILE WASM",
		run:       runRules,
		files:     true,
		argValues: func() []string { return []string{"list", "check", "try"} },
	}
}

// runRules is the loop for writing a rule file: `list` shows what is loaded,
// `check` validates a file the way the loader does and says where it is
// wrong, and `try` runs the matcher with a candidate file against a local
// Wasm. All three work offline and read files only.
func runRules(args []string, stdout, stderr io.Writer) int {
	jsonMode := jsonRequested(args)
	fs := newFlagSet("rules", stderr, jsonMode)
	// Read by jsonRequested before parsing; defined so --json is accepted.
	fs.Bool("json", false, "print JSON (env SEP47IDX_JSON)")
	dir := fs.String("rules", "", "load the rule files from this directory instead of the embedded set")
	threshold := fs.Float64("partial-threshold", match.DefaultPartialThreshold, "match.partial_threshold, as for sync (try)")
	resolveLimits := config.RegisterLimits(fs)
	operands, err := parsePaths(fs, args)
	if err != nil {
		return readExit("rules", err, stderr, jsonMode)
	}
	if len(operands) == 0 {
		return fail(stderr, jsonMode, "rules", clierr.Newf("bad_request", "name a subcommand: list, check FILE or try FILE WASM"))
	}
	var rulesFS iofs.FS = rules.FS
	if *dir != "" {
		rulesFS = os.DirFS(*dir)
	}
	sub, operands := operands[0], operands[1:]
	var code int
	switch {
	case sub == "list" && len(operands) == 0:
		code = rulesList(rulesFS, jsonMode, stdout, stderr)
	case sub == "check" && len(operands) == 1:
		code = rulesCheck(rulesFS, operands[0], jsonMode, stdout, stderr)
	case sub == "try" && len(operands) == 2:
		limits, err := resolveLimits()
		if err != nil {
			return readExit("rules", err, stderr, jsonMode)
		}
		code = rulesTry(rulesFS, operands[0], operands[1], limits, *threshold, jsonMode, stdout, stderr)
	default:
		return fail(stderr, jsonMode, "rules", clierr.Newf("bad_request", "usage: rules list | rules check FILE | rules try FILE WASM"))
	}
	return code
}

// ruleListing is one loaded rule file as `rules list` shows it.
type ruleListing struct {
	SEP            int    `json:"sep"`
	RulesetVersion string `json:"ruleset_version"`
	File           string `json:"file"`
	SHA256         string `json:"sha256"`
	Source         string `json:"source"`
	Required       int    `json:"required"`
	Optional       int    `json:"optional"`
	Events         int    `json:"events"`
	Requires       []int  `json:"requires"`
}

func rulesList(fsys iofs.FS, jsonMode bool, stdout, stderr io.Writer) int {
	files, err := match.LoadRules(fsys)
	if err != nil {
		return fail(stderr, jsonMode, "rules", err)
	}
	list := make([]ruleListing, 0, len(files))
	for _, r := range files {
		name := fmt.Sprintf("sep-%04d.json", r.SEP)
		b, err := iofs.ReadFile(fsys, name)
		if err != nil {
			return fail(stderr, jsonMode, "rules", err)
		}
		sum := sha256.Sum256(b)
		requires := r.Requires
		if requires == nil {
			requires = []int{}
		}
		list = append(list, ruleListing{SEP: r.SEP, RulesetVersion: r.RulesetVersion, File: name, SHA256: hex.EncodeToString(sum[:]),
			Source: r.Source, Required: len(r.Required), Optional: len(r.Optional), Events: len(r.Events), Requires: requires})
	}
	if jsonMode {
		if err := jsonOutput(stdout, list); err != nil {
			return fail(stderr, jsonMode, "rules", err)
		}
		return exitOK
	}
	for _, l := range list {
		requires := ""
		if len(l.Requires) > 0 {
			requires = ", requires " + sepList("SEP-", l.Requires)
		}
		if _, err := fmt.Fprintf(stdout, "SEP-%d  %s  %s\n  sha256: %s\n  rules:  %d required, %d optional, %d events%s\n  source: %s\n",
			l.SEP, l.RulesetVersion, l.File, l.SHA256, l.Required, l.Optional, l.Events, requires, l.Source); err != nil {
			return fail(stderr, jsonMode, "rules", err)
		}
	}
	return exitOK
}

// ruleCheckResult is what `rules check` reports. Warnings do not fail the
// check; Problems do.
type ruleCheckResult struct {
	File           string          `json:"file"`
	OK             bool            `json:"ok"`
	SEP            int             `json:"sep,omitempty"`
	RulesetVersion string          `json:"ruleset_version,omitempty"`
	Problems       []match.Problem `json:"problems"`
	Warnings       []string        `json:"warnings"`
}

var ruleFileName = regexp.MustCompile(`^sep-([0-9]{4,6})\.json$`)

// checkRuleFile runs every check LoadRules does, on one candidate: the file
// parses and validates (with the position of the first defect), a name of the
// sep-NNNN.json form names the SEP inside, and the candidate does not close a
// requires cycle among the loaded files. It also returns the parsed file when
// it is valid.
func checkRuleFile(fsys iofs.FS, file string, b []byte) (ruleCheckResult, match.RuleFile) {
	res := ruleCheckResult{File: file, Problems: []match.Problem{}, Warnings: []string{}}
	r, problem := match.CheckRuleFile(b)
	if problem != nil {
		res.Problems = append(res.Problems, *problem)
		return res, match.RuleFile{}
	}
	res.SEP, res.RulesetVersion = r.SEP, r.RulesetVersion
	base := filepath.Base(file)
	if m := ruleFileName.FindStringSubmatch(base); m != nil {
		if want := fmt.Sprintf("sep-%04d.json", r.SEP); base != want {
			line, col := lineColumnOfKey(b, "sep")
			res.Problems = append(res.Problems, match.Problem{Path: "sep", Line: line, Column: col,
				Message: fmt.Sprintf("%s holds sep %d; name it %s", base, r.SEP, want)})
		}
	} else {
		res.Warnings = append(res.Warnings, fmt.Sprintf("the loader only reads files named sep-NNNN.json; save this one as %s in rules/", fmt.Sprintf("sep-%04d.json", r.SEP)))
	}
	loaded, err := match.LoadRules(fsys)
	if err != nil {
		res.Warnings = append(res.Warnings, "the loaded rule files do not load, so the checks against them were skipped: "+err.Error())
		return finish(res), r
	}
	var set []match.RuleFile
	replaces := ""
	for _, l := range loaded {
		if l.SEP == r.SEP {
			replaces = l.RulesetVersion
			continue
		}
		set = append(set, l)
	}
	if replaces != "" && replaces == r.RulesetVersion {
		res.Warnings = append(res.Warnings, fmt.Sprintf("ruleset_version %s is the version already loaded for SEP-%d; change it if any rule changed, so sync --recompute re-matches", r.RulesetVersion, r.SEP))
	}
	set = append(set, r)
	known := map[int]bool{}
	for _, s := range set {
		known[s.SEP] = true
	}
	for i, req := range r.Requires {
		if !known[req] {
			line, col := lineColumnOfPath(b, fmt.Sprintf("requires[%d]", i))
			res.Warnings = append(res.Warnings, fmt.Sprintf("%d:%d: requires SEP-%d has no rule file; no contract can match SEP-%d until it exists", line, col, req, r.SEP))
		}
	}
	if err := match.CheckSet(set); err != nil {
		line, col := lineColumnOfKey(b, "requires")
		res.Problems = append(res.Problems, match.Problem{Path: "requires", Line: line, Column: col, Message: err.Error()})
	}
	return finish(res), r
}

func finish(r ruleCheckResult) ruleCheckResult {
	r.OK = len(r.Problems) == 0
	return r
}

func lineColumnOfKey(b []byte, key string) (int, int) { return match.Locate(b, key) }

func lineColumnOfPath(b []byte, p string) (int, int) { return match.Locate(b, p) }

func rulesCheck(fsys iofs.FS, file string, jsonMode bool, stdout, stderr io.Writer) int {
	b, err := readRuleFile(file)
	if err != nil {
		return fail(stderr, jsonMode, "rules", err)
	}
	res, _ := checkRuleFile(fsys, file, b)
	if jsonMode {
		if err := jsonOutput(stdout, res); err != nil {
			return fail(stderr, jsonMode, "rules", err)
		}
	} else if err := writeRuleCheck(stdout, res); err != nil {
		return fail(stderr, jsonMode, "rules", err)
	}
	if !res.OK {
		return exitError
	}
	return exitOK
}

func writeRuleCheck(w io.Writer, res ruleCheckResult) error {
	for _, p := range res.Problems {
		loc := res.File
		if p.Line > 0 {
			loc = fmt.Sprintf("%s:%d:%d", res.File, p.Line, p.Column)
		}
		path := ""
		if p.Path != "" {
			path = p.Path + ": "
		}
		if _, err := fmt.Fprintf(w, "%s: %s%s\n", loc, path, p.Message); err != nil {
			return err
		}
	}
	for _, warn := range res.Warnings {
		if _, err := fmt.Fprintf(w, "%s: warning: %s\n", res.File, warn); err != nil {
			return err
		}
	}
	if res.OK {
		_, err := fmt.Fprintf(w, "%s: ok (SEP-%d, %s)\n", res.File, res.SEP, res.RulesetVersion)
		return err
	}
	return nil
}

// readRuleFile reads a rule file. Rule files are small; the bound only
// stops a mistyped path to a huge file.
func readRuleFile(file string) ([]byte, error) {
	f, err := os.Open(file) // #nosec G304 -- the operator names the rule file to check; it is only read
	if errors.Is(err, iofs.ErrNotExist) {
		return nil, clierr.Newf("bad_request", "%v", err)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only handle
	const maxRuleFileBytes = 1 << 20
	b, err := io.ReadAll(io.LimitReader(f, maxRuleFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", file, err)
	}
	if len(b) > maxRuleFileBytes {
		return nil, clierr.Newf("bad_request", "%s is larger than %d bytes", file, maxRuleFileBytes)
	}
	return b, nil
}

// ruleTryResult is `rules try --json`: the verdict in the shape of an
// interface_matches element of the API.
type ruleTryResult struct {
	File        string           `json:"file"`
	Wasm        string           `json:"wasm"`
	WasmHash    string           `json:"wasm_hash"`
	ParseStatus string           `json:"parse_status"`
	Match       *store.WasmMatch `json:"match"`
}

func rulesTry(fsys iofs.FS, file, wasm string, limits config.Limits, threshold float64, jsonMode bool, stdout, stderr io.Writer) int {
	b, err := readRuleFile(file)
	if err != nil {
		return fail(stderr, jsonMode, "rules", err)
	}
	res, candidate := checkRuleFile(fsys, file, b)
	if !res.OK {
		// A file that does not load cannot be tried: say why, as check does.
		if err := writeRuleCheck(stderr, res); err != nil {
			return fail(stderr, jsonMode, "rules", err)
		}
		return exitError
	}
	loaded, err := match.LoadRules(fsys)
	if err != nil {
		return fail(stderr, jsonMode, "rules", err)
	}
	set := []match.RuleFile{candidate}
	for _, l := range loaded {
		if l.SEP != candidate.SEP {
			set = append(set, l)
		}
	}
	sort.Slice(set, func(i, j int) bool { return set[i].SEP < set[j].SEP })
	lim := limits.Sepmeta()
	// Read as inspect does (#366): through the open file, never the whole
	// module in memory, with the same size cap and missing-file error.
	f, size, err := openWasmFile(wasm, lim.MaxWasmBytes)
	if err != nil {
		return fail(stderr, jsonMode, "rules", err)
	}
	defer func() { _ = f.Close() }() // read-only handle
	ix := &ingest.Indexer{Rules: set, Matcher: match.Matcher{PartialThreshold: threshold}.WithRules(set), Limits: lim,
		Claims: claims.Default(lim), Log: slog.New(slog.NewJSONHandler(stderr, nil)), Now: time.Now}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	e, err := ix.InspectAt(ctx, f, size)
	if err != nil {
		return fail(stderr, jsonMode, "rules", err)
	}
	var verdict *store.WasmMatch
	for i := range e.Matches {
		if e.Matches[i].SEP == candidate.SEP {
			verdict = &e.Matches[i]
		}
	}
	if verdict == nil {
		return fail(stderr, jsonMode, "rules", fmt.Errorf("the analysis gave no verdict for SEP-%d (parse status %s)", candidate.SEP, e.ParseStatus))
	}
	out := ruleTryResult{File: file, Wasm: wasm, WasmHash: e.Hash, ParseStatus: e.ParseStatus, Match: verdict}
	if jsonMode {
		if err := jsonOutput(stdout, out); err != nil {
			return fail(stderr, jsonMode, "rules", err)
		}
		return exitOK
	}
	if err := writeRuleTry(stdout, out); err != nil {
		return fail(stderr, jsonMode, "rules", err)
	}
	return exitOK
}

// writeRuleTry prints the verdict the way `wasm` and `inspect` print an
// inferred match, then the matched variants, which they only carry in JSON.
func writeRuleTry(w io.Writer, r ruleTryResult) error {
	m := r.Match
	if _, err := fmt.Fprintf(w, "%s: %s (parser), local file %s, tried with %s\n", r.WasmHash, r.ParseStatus, r.Wasm, path.Base(filepath.ToSlash(r.File))); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "Inferred SEP-%d: %s (%s), %d functions matched\n", m.SEP, m.Status, m.RulesetVersion, m.OKCount); err != nil {
		return err
	}
	if err := writeMatchEvidence(w, *m); err != nil {
		return err
	}
	var variants map[string]string
	if err := json.Unmarshal(m.MatchedVariants, &variants); err == nil && len(variants) > 0 {
		keys := make([]string, 0, len(variants))
		for k := range variants {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = k + "=" + variants[k]
		}
		if _, err := fmt.Fprintf(w, "  Matched variants: %s\n", strings.Join(parts, ", ")); err != nil {
			return err
		}
	}
	return nil
}
