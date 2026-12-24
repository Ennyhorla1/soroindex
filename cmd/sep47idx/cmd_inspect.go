package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	iofs "io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Soroban-CII/soroindex/internal/claims"
	"github.com/Soroban-CII/soroindex/internal/clierr"
	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/ingest"
	"github.com/Soroban-CII/soroindex/internal/match"
	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
	"github.com/Soroban-CII/soroindex/rules"
)

func init() {
	commands["inspect"] = command{summary: "analyze local Wasm files or directories offline, as the indexer would", run: runInspect, files: true}
}

// Directory walking bounds for inspect. The default reaches
// <workspace>/contracts/<name>/target/<triple>/release from a workspace root;
// the cap stops a mistyped path such as / from walking a whole filesystem.
const (
	defaultInspectDepth = 8
	maxInspectDepth     = 64
)

// runInspect runs the indexer's own analysis over local files. It opens no
// database and makes no RPC call, so authors can check a build before
// deploying it. Files are parsed, never executed.
//
// One file argument keeps the original output: a text report, or with
// --json one indented JSON object. Several arguments, a directory, or
// --ndjson switch to one result per file: a text block each, or with
// --json/--ndjson one JSON object per line (NDJSON), so a CI pipeline can
// check every contract in a workspace in one call.
func runInspect(args []string, stdout, stderr io.Writer) int {
	jsonMode := jsonRequested(args) || argBool(args, "ndjson")
	fs := newFlagSet("inspect", stderr, jsonMode)
	asJSON := fs.Bool("json", false, "print JSON (env SEP47IDX_JSON); with several files or a directory, one object per line")
	ndjson := fs.Bool("ndjson", false, "print one JSON object per file, one per line, even for a single file (env SEP47IDX_NDJSON)")
	maxDepth := fs.Int("max-depth", defaultInspectDepth, fmt.Sprintf("directory levels searched below a directory argument for .wasm files, 0..%d; 0 reads only the directory itself (env SEP47IDX_MAX_DEPTH)", maxInspectDepth))
	require := fs.Int("require-match", 0, "exit 1 unless the inferred status for this SEP is match, for every file (env SEP47IDX_REQUIRE_MATCH)")
	threshold := fs.Float64("partial-threshold", match.DefaultPartialThreshold, "match.partial_threshold, as for sync")
	resolveLimits := config.RegisterLimits(fs)
	paths, err := parsePaths(fs, args)
	if err == nil {
		err = config.ApplyEnv(fs, os.LookupEnv)
	}
	if err != nil {
		return readExit("inspect", err, stderr, jsonMode)
	}
	jsonMode = jsonMode || *ndjson
	if len(paths) == 0 {
		return fail(stderr, jsonMode, "inspect", clierr.Newf("bad_request", "name at least one Wasm file or directory"))
	}
	if *require < 0 {
		return readExit("inspect", clierr.Newf("bad_request", "--require-match must be a positive SEP number"), stderr, jsonMode)
	}
	if *maxDepth < 0 || *maxDepth > maxInspectDepth {
		return fail(stderr, jsonMode, "inspect", clierr.Newf("bad_request", "--max-depth must be 0..%d", maxInspectDepth))
	}
	limits, err := resolveLimits()
	if err != nil {
		return readExit("inspect", err, stderr, jsonMode)
	}
	lim := limits.Sepmeta()
	ruleFiles, err := match.LoadRules(rules.FS)
	if err != nil {
		return readExit("inspect", err, stderr, jsonMode)
	}
	if *require > 0 && !hasRule(ruleFiles, *require) {
		return readExit("inspect", clierr.Newf("bad_request", "--require-match %d: no rule file for SEP-%d", *require, *require), stderr, jsonMode)
	}
	versions, err := match.LoadVersions(rules.FS, ruleFiles)
	if err != nil {
		return readExit("inspect", err, stderr, jsonMode)
	}
	ix := &ingest.Indexer{Rules: ruleFiles, Matcher: match.Matcher{PartialThreshold: *threshold}.WithRules(ruleFiles), Limits: lim,
		Claims: claims.Default(lim), Log: slog.New(slog.NewJSONHandler(stderr, nil)), Now: time.Now, Versions: versions.Highest}
	inspectFile := func(path string) (ingest.Evidence, error) {
		// Open the file so InspectAt can use ReadCustomSectionsAt: the whole
		// module is never loaded into memory, only the custom section payloads.
		f, size, err := openWasmFile(path, lim.MaxWasmBytes)
		if err != nil {
			return ingest.Evidence{}, err
		}
		defer func() { _ = f.Close() }() // read-only handle
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		return ix.InspectAt(ctx, f, size)
	}

	targets, multi := collectWasm(paths, *maxDepth)
	if !multi && !*ndjson {
		return inspectOne(targets[0], inspectFile, *asJSON, *require, stdout, stderr, jsonMode)
	}
	return inspectMany(targets, inspectFile, *asJSON || *ndjson, *require, stdout, stderr, jsonMode)
}

// inspectOne is the original single-file output, unchanged.
func inspectOne(t wasmTarget, inspectFile func(string) (ingest.Evidence, error), asJSON bool, require int, stdout, stderr io.Writer, jsonMode bool) int {
	if t.err != nil {
		return readExit("inspect", t.err, stderr, jsonMode)
	}
	e, err := inspectFile(t.path)
	if err != nil {
		return readExit("inspect", err, stderr, jsonMode)
	}
	if asJSON {
		err = jsonOutput(stdout, e)
	} else {
		err = writeInspect(stdout, t.path, e)
	}
	if err != nil {
		return readExit("inspect", err, stderr, jsonMode)
	}
	if req := checkRequired(e, require); req != nil && !req.OK {
		return readExit("inspect", clierr.Newf("not_matched", "required interface does not match: SEP-%d is %s", req.SEP, req.Status), stderr, jsonMode)
	}
	return exitOK
}

// inspectResult is one NDJSON line: exactly one of Evidence and Error is
// set. RequiredMatch is present when --require-match was given and the file
// was analysed.
type inspectResult struct {
	Path          string           `json:"path"`
	Evidence      *ingest.Evidence `json:"evidence,omitempty"`
	RequiredMatch *requiredMatch   `json:"required_match,omitempty"`
	Error         *resultError     `json:"error,omitempty"`
}

// resultError has the shape of a CLI JSON error's "error" member.
type resultError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// requiredMatch reports the --require-match verdict for one file.
type requiredMatch struct {
	SEP    int    `json:"sep"`
	Status string `json:"status"`
	OK     bool   `json:"ok"`
}

// checkRequired returns the --require-match verdict, nil without the flag.
// A SEP the analysis did not evaluate fails: an absent verdict must not
// read as a match.
func checkRequired(e ingest.Evidence, sep int) *requiredMatch {
	if sep <= 0 {
		return nil
	}
	for _, m := range e.Matches {
		if m.SEP == sep {
			return &requiredMatch{SEP: sep, Status: m.Status, OK: m.Status == string(match.StatusMatch)}
		}
	}
	return &requiredMatch{SEP: sep, Status: "not_evaluated", OK: false}
}

// inspectMany reports every file, then fails once, naming each file that
// could not be analysed or failed --require-match.
func inspectMany(targets []wasmTarget, inspectFile func(string) (ingest.Evidence, error), asJSON bool, require int, stdout, stderr io.Writer, jsonMode bool) int {
	var failed []string
	failCode := ""
	for i, t := range targets {
		r := inspectResult{Path: t.path}
		err := t.err
		if err == nil {
			var e ingest.Evidence
			if e, err = inspectFile(t.path); err == nil {
				r.Evidence = &e
				r.RequiredMatch = checkRequired(e, require)
			}
		}
		var reason string
		switch {
		case err != nil:
			code, _ := clierr.Classify(err)
			r.Error = &resultError{Code: code, Message: err.Error()}
			reason = code + ": " + err.Error()
			if failCode == "" || failCode == "not_matched" {
				failCode = code
			}
		case r.RequiredMatch != nil && !r.RequiredMatch.OK:
			reason = fmt.Sprintf("not_matched: SEP-%d is %s", r.RequiredMatch.SEP, r.RequiredMatch.Status)
			if failCode == "" {
				failCode = "not_matched"
			}
		}
		if reason != "" {
			failed = append(failed, t.path+" ("+reason+")")
		}
		var werr error
		if asJSON {
			werr = writeNDJSON(stdout, r)
		} else {
			werr = writeInspectResult(stdout, i > 0, r)
		}
		if werr != nil {
			return fail(stderr, jsonMode, "inspect", werr)
		}
	}
	if len(failed) > 0 {
		return fail(stderr, jsonMode, "inspect", clierr.Newf(failCode, "%d of %d files failed: %s", len(failed), len(targets), strings.Join(failed, "; ")))
	}
	return exitOK
}

func writeNDJSON(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// writeInspectResult writes one file's text block, a blank line apart from
// the previous one.
func writeInspectResult(w io.Writer, separate bool, r inspectResult) error {
	if separate {
		if _, err := io.WriteString(w, "\n"); err != nil {
			return err
		}
	}
	if r.Error != nil {
		_, err := fmt.Fprintf(w, "%s: not analysed (%s): %s\n", r.Path, r.Error.Code, r.Error.Message)
		return err
	}
	if err := writeInspect(w, r.Path, *r.Evidence); err != nil {
		return err
	}
	if r.RequiredMatch != nil && !r.RequiredMatch.OK {
		_, err := fmt.Fprintf(w, "Required SEP-%d: %s, not match\n", r.RequiredMatch.SEP, r.RequiredMatch.Status)
		return err
	}
	return nil
}

// parsePaths collects positional paths wherever they sit among the flags:
// before them, after them, or between them.
func parsePaths(fs *flag.FlagSet, args []string) ([]string, error) {
	var paths []string
	for {
		for len(args) > 0 && (args[0] == "-" || !strings.HasPrefix(args[0], "-")) {
			paths = append(paths, args[0])
			args = args[1:]
		}
		if len(args) == 0 {
			return paths, nil
		}
		if args[0] == "--" {
			return append(paths, args[1:]...), nil
		}
		if err := parse(fs, args); err != nil {
			return nil, err
		}
		args = fs.Args()
	}
}

// wasmTarget is one file to inspect, or a path that could not be turned into
// one, with the reason.
type wasmTarget struct {
	path string
	err  error
}

// collectWasm expands the arguments into files in argument order: a file is
// taken as named, whatever its extension; a directory contributes its .wasm
// files in lexical order, at most maxDepth levels down. multi is true when
// there is more than one argument or any directory, which selects the
// one-result-per-file output. A path named twice is inspected once.
func collectWasm(paths []string, maxDepth int) (targets []wasmTarget, multi bool) {
	multi = len(paths) > 1
	seen := map[string]bool{}
	add := func(t wasmTarget) {
		key := filepath.Clean(t.path)
		if seen[key] {
			return
		}
		seen[key] = true
		targets = append(targets, t)
	}
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil || !info.IsDir() {
			// A missing or unreadable path is reported by openWasmFile with
			// the same error a single-file run gives.
			add(wasmTarget{path: p})
			continue
		}
		multi = true
		files, err := walkWasm(p, maxDepth)
		if err == nil && len(files) == 0 {
			err = clierr.Newf("bad_request", "no .wasm files in %s within --max-depth %d", p, maxDepth)
		}
		if err != nil {
			add(wasmTarget{path: p, err: err})
			continue
		}
		for _, f := range files {
			add(wasmTarget{path: f})
		}
	}
	return targets, multi
}

// walkWasm lists the regular .wasm files under root, descending at most
// maxDepth directory levels. Symbolic links are not followed, so a link
// cycle cannot loop and a link cannot lead outside the tree.
func walkWasm(root string, maxDepth int) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(p string, d iofs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && dirDepth(root, p) > maxDepth {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() && strings.EqualFold(filepath.Ext(p), ".wasm") {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", root, err)
	}
	return files, nil
}

// dirDepth counts the directory levels from root down to dir.
func dirDepth(root, dir string) int {
	rel, err := filepath.Rel(root, dir)
	if err != nil || rel == "." {
		return 0
	}
	return strings.Count(filepath.ToSlash(rel), "/") + 1
}

// openWasmFile opens the file at path, checks that it is within limit bytes,
// and returns the open handle and its size.  The caller is responsible for
// closing the returned *os.File.  The file is opened read-only; the whole
// module is never loaded into memory — InspectAt calls ReadCustomSectionsAt
// on the handle to read only the custom sections.
func openWasmFile(path string, limit int) (*os.File, int64, error) {
	f, err := os.Open(path) // #nosec G304 G703 -- the operator names the local file to inspect; it is only read
	if errors.Is(err, iofs.ErrNotExist) {
		// The operator named a path that is not there: bad input, not an
		// internal failure.
		return nil, 0, clierr.Newf("bad_request", "%v", err)
	}
	if err != nil {
		return nil, 0, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, fmt.Errorf("stat %s: %w", path, err)
	}
	if fi.Size() > int64(limit) {
		_ = f.Close()
		return nil, 0, fmt.Errorf("%s: %w: larger than the %d-byte total Wasm limit", path, sepmeta.ErrLimit, limit)
	}
	return f, fi.Size(), nil
}

func hasRule(files []match.RuleFile, sep int) bool {
	for _, rf := range files {
		if rf.SEP == sep {
			return true
		}
	}
	return false
}

func writeInspect(w io.Writer, path string, e ingest.Evidence) error {
	if _, err := fmt.Fprintf(w, "%s: %s (parser %s), local file %s, not indexed\n", e.Hash, e.ParseStatus, e.ParserVersion, path); err != nil {
		return err
	}
	return writeEvidence(w, e.Meta, e.ParseError, e.InterfaceVersion, e.InterfacePrerelease, e.Claims, e.Anomalies, e.Matches)
}
