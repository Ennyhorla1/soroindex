package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"io/fs"

	"github.com/Soroban-CII/soroindex/internal/clierr"
	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/jsonschema"
	"github.com/Soroban-CII/soroindex/internal/match"
	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
	"github.com/Soroban-CII/soroindex/rules"
)

func init() {
	commands["rules"] = command{
		run:     runRules,
		summary: "list, validate and try rule files",
	}
}

type ruleListEntry struct {
	SEP            int    `json:"sep"`
	RulesetVersion string `json:"ruleset_version"`
	Source         string `json:"source"`
	SHA256         string `json:"sha256"`
	File           string `json:"file"`
}

type ruleCheckResult struct {
	File   string   `json:"file"`
	OK     bool     `json:"ok"`
	Errors []string `json:"errors,omitempty"`
}

type ruleTryResult struct {
	RuleFile      string           `json:"rule_file"`
	Wasm          string           `json:"wasm"`
	Status        match.Status     `json:"status"`
	OKCount       int              `json:"ok_count"`
	RequiredCount int              `json:"required_count"`
	Missing       []string         `json:"missing"`
	Mismatched    []match.Mismatch `json:"mismatched"`
}

func runRules(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		errorf(stderr, "usage: sep47idx rules <list|check|try> [flags] ...\n")
		return exitError
	}

	sub := args[0]
	subArgs := args[1:]

	switch sub {
	case "list":
		return runRulesList(subArgs, stdout, stderr)
	case "check":
		return runRulesCheck(subArgs, stdout, stderr)
	case "try":
		return runRulesTry(subArgs, stdout, stderr)
	default:
		err := clierr.New("bad_request", fmt.Sprintf("unknown rules subcommand %q", sub))
		if jsonRequested(args) {
			return fail(stderr, true, "sep47idx rules", err)
		}
		errorf(stderr, "sep47idx rules: %v\n", err)
		return exitError
	}
}

func runRulesList(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("rules list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	jsonMode := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return readExit("rules list", err, stderr, *jsonMode)
	}
	if fs.NArg() != 0 {
		return readExit("rules list", fmt.Errorf("takes no positional arguments"), stderr, *jsonMode)
	}

	entries, err := loadEmbeddedRuleSummaries()
	if err != nil {
		return readExit("rules list", err, stderr, *jsonMode)
	}

	if *jsonMode {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(entries); err != nil {
			return readExit("rules list", err, stderr, *jsonMode)
		}
		return exitOK
	}

	for _, e := range entries {
		_, _ = fmt.Fprintf(stdout, "SEP %d (%s)\n  version: %s\n  sha256:  %s\n  source:  %s\n", e.SEP, e.File, e.RulesetVersion, e.SHA256, e.Source)
	}
	return exitOK
}

type ruleSummaryItem struct {
	File           string `json:"file"`
	SEP            int    `json:"sep"`
	RulesetVersion string `json:"ruleset_version"`
	Source         string `json:"source"`
	SHA256         string `json:"sha256"`
}

func loadEmbeddedRuleSummaries() ([]ruleSummaryItem, error) {
	var items []ruleSummaryItem
	matches, err := fs.Glob(rules.FS, "sep-*.json")
	if err != nil {
		return nil, err
	}
	sort.Strings(matches)
	for _, name := range matches {
		raw, err := fs.ReadFile(rules.FS, name)
		if err != nil {
			return nil, err
		}
		rf, err := match.ParseRuleFile(raw)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(raw)
		items = append(items, ruleSummaryItem{
			File:           name,
			SEP:            rf.SEP,
			RulesetVersion: rf.RulesetVersion,
			Source:         rf.Source,
			SHA256:         hex.EncodeToString(sum[:]),
		})
	}
	return items, nil
}

func runRulesCheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("rules check", flag.ContinueOnError)
	fs.SetOutput(stderr)
	jsonMode := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return readExit("rules check", err, stderr, *jsonMode)
	}
	if fs.NArg() != 1 {
		return readExit("rules check", fmt.Errorf("takes exactly one file argument"), stderr, *jsonMode)
	}

	filePath := fs.Arg(0)
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return readExit("rules check", err, stderr, *jsonMode)
	}

	sSchemaRaw, err := fs.ReadFile(rules.FS, "schema.json")
	if err != nil {
		return readExit("rules check", fmt.Errorf("read rules/schema.json: %w", err), stderr, *jsonMode)
	}
	s, err := jsonschema.Compile(sSchemaRaw)
	if err != nil {
		return readExit("rules check", fmt.Errorf("compile schema: %w", err), stderr, *jsonMode)
	}

	errList, err := s.ValidateJSON(raw)
	if err != nil {
		return readExit("rules check", err, stderr, *jsonMode)
	}

	var errStrs []string
	for _, e := range errList {
		errStrs = append(errStrs, e.Error())
	}

	if len(errStrs) == 0 {
		if _, err := match.ParseRuleFile(raw); err != nil {
			errStrs = append(errStrs, err.Error())
		}
	}

	ok := len(errStrs) == 0
	res := ruleCheckResult{
		File:   filePath,
		OK:     ok,
		Errors: errStrs,
	}

	if *jsonMode {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(res)
		if !ok {
			return exitError
		}
		return exitOK
	}

	if !ok {
		for _, e := range errStrs {
			_, _ = fmt.Fprintln(stdout, e)
		}
		return exitError
	}

	_, _ = fmt.Fprintf(stdout, "%s: OK\n", filePath)
	return exitOK
}

func runRulesTry(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("rules try", flag.ContinueOnError)
	fs.SetOutput(stderr)
	jsonMode := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return readExit("rules try", err, stderr, *jsonMode)
	}
	if fs.NArg() != 2 {
		return readExit("rules try", fmt.Errorf("takes exactly two arguments: FILE and WASM"), stderr, *jsonMode)
	}

	rulePath := fs.Arg(0)
	wasmPath := fs.Arg(1)

	rawRule, err := os.ReadFile(rulePath)
	if err != nil {
		return readExit("rules try", err, stderr, *jsonMode)
	}
	rf, err := match.ParseRuleFile(rawRule)
	if err != nil {
		return readExit("rules try", err, stderr, *jsonMode)
	}

	rawWasm, err := os.ReadFile(wasmPath)
	if err != nil {
		return readExit("rules try", err, stderr, *jsonMode)
	}

	limits := config.Limits{}.Defaults()
	parsed, err := sepmeta.ReadCustomSectionsAt(rawWasm, limits)
	if err != nil {
		return readExit("rules try", err, stderr, *jsonMode)
	}

	var res match.Result
	if len(parsed.Spec) == 0 {
		res = match.NoSpec(rf)
	} else {
		res = match.Match(parsed.Spec, rf)
	}

	tryRes := ruleTryResult{
		RuleFile:      rulePath,
		Wasm:          wasmPath,
		Status:        res.Status,
		OKCount:       res.OKCount,
		RequiredCount: res.RequiredCount,
		Missing:       res.Missing,
		Mismatched:    res.Mismatched,
	}

	if *jsonMode {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(tryRes)
		return exitOK
	}

	_, _ = fmt.Fprintf(stdout, "rule file: %s\nwasm file:  %s\nstatus:    %s (%d/%d required)\n", rulePath, wasmPath, res.Status, res.OKCount, res.RequiredCount)
	for _, m := range res.Missing {
		_, _ = fmt.Fprintf(stdout, "missing:   %s\n", m)
	}
	for _, m := range res.Mismatched {
		_, _ = fmt.Fprintf(stdout, "mismatch:  %s: got %s, reason %s\n", m.Fn, m.Got, m.Reason)
	}
	return exitOK
}

func readExit(cmd string, err error, stderr io.Writer, jsonMode bool) int {
	clErr := clierr.New("bad_request", err.Error())
	if jsonMode {
		_ = fail(stderr, true, "sep47idx "+cmd, clErr)
	} else {
		_ = fail(stderr, false, "sep47idx "+cmd, clErr)
	}
	return exitError
}
