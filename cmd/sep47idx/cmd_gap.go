package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/Soroban-CII/soroindex/internal/clierr"
	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/match"
	"github.com/Soroban-CII/soroindex/internal/outreach"
	"github.com/Soroban-CII/soroindex/internal/store"
	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
	"github.com/Soroban-CII/soroindex/rules"
)

func init() {
	commands["gap"] = command{
		summary: "list contracts that match a SEP's interface but declare nothing (inferred)",
		run:     runGap,
	}
}

// gapOutput is the --json shape. tier is always "inferred": these contracts
// make no claim (CLAUDE.md §5.6).
type gapOutput struct {
	SEP            int            `json:"sep"`
	Tier           string         `json:"tier"`
	RulesetVersion string         `json:"ruleset_version"`
	ParserVersion  string         `json:"parser_version"`
	Count          int            `json:"count"`
	Contracts      []store.GapRow `json:"contracts"`
	NextCursor     *string        `json:"next_cursor,omitempty"`
}

// outreachOutput is the --outreach --json shape. Like gapOutput, it says
// "inferred": none of these contracts declares a SEP.
type outreachOutput struct {
	SEP            int              `json:"sep"`
	Tier           string           `json:"tier"`
	RulesetVersion string           `json:"ruleset_version"`
	ParserVersion  string           `json:"parser_version"`
	Groups         []outreach.Group `json:"groups"`
	TotalGroups    int              `json:"total_groups"`
	TotalContracts int              `json:"total_contracts"`
}

// runGap implements `sep47idx gap --sep 41 [--limit N] [--cursor C] [--json]`
// and the grouped `--outreach` form.
func runGap(args []string, stdout, stderr io.Writer) int {
	jsonMode := jsonRequested(args)
	flags := newFlagSet("gap", stderr, jsonMode)
	resolve := config.RegisterCommon(flags)
	sep := flags.Int("sep", 41, "SEP number")
	limit := flags.Int("limit", 50, "page size, 1..500 (with --outreach: maximum Wasm hashes)")
	cursor := flags.String("cursor", "", "opaque continuation cursor")
	outreachMode := flags.Bool("outreach", false, "group the gap by Wasm hash with a contractmeta! line and pull-request body")
	csvMode := flags.Bool("csv", false, "print CSV: a header row, then one row per contract with the inferred label and ruleset version")
	markdownMode := flags.Bool("markdown", false, "print a Markdown table with the inferred label and ruleset version")
	if err := parse(flags, args); err != nil {
		return readExit("gap", err, stderr, jsonMode)
	}
	cfg, err := resolve()
	if err != nil {
		return fail(stderr, jsonMode, "gap", err)
	}
	if flags.NArg() != 0 || *sep < 1 || *sep > 999999 || *limit < 1 || *limit > 500 {
		return fail(stderr, jsonMode, "gap", clierr.Newf("bad_request", "unexpected argument, invalid SEP or limit (want 1..500)"))
	}
	if formats := countTrue(*csvMode, *markdownMode, cfg.JSON); formats > 1 {
		return fail(stderr, jsonMode, "gap", clierr.Newf("bad_request", "--csv, --markdown and --json are mutually exclusive"))
	}
	if *outreachMode && (*csvMode || *markdownMode) {
		return fail(stderr, jsonMode, "gap", clierr.Newf("bad_request", "--outreach already prints Markdown or --json; it does not combine with --csv or --markdown"))
	}
	if *outreachMode && *cursor != "" {
		return fail(stderr, jsonMode, "gap", clierr.Newf("bad_request", "--outreach groups the whole gap and does not page; --limit caps the number of Wasm hashes"))
	}
	ruleFiles, err := match.LoadRules(rules.FS)
	if err != nil {
		return fail(stderr, jsonMode, "gap", fmt.Errorf("rules: %w", err))
	}
	ruleset := ""
	for _, r := range ruleFiles {
		if r.SEP == *sep {
			ruleset = r.RulesetVersion
		}
	}
	if ruleset == "" {
		return fail(stderr, jsonMode, "gap", clierr.Newf("not_found", "no rule file for SEP-%d, so no interface can be inferred", *sep))
	}
	if _, err := os.Stat(cfg.DB); err != nil {
		return fail(stderr, jsonMode, "gap", clierr.Newf("bad_request", "%v (run sync first)", err))
	}
	ctx, cancel := context.WithTimeout(context.Background(), cfg.RPCTimeout)
	defer cancel()
	st, err := store.Open(ctx, cfg.DB, store.Options{Passphrase: cfg.Network.Passphrase, ReadOnly: true})
	if err != nil {
		return fail(stderr, jsonMode, "gap", err)
	}
	defer func() { _ = st.Close() }() // read-only

	if *outreachMode {
		return runGapOutreach(ctx, st, *sep, ruleset, *limit, cfg.JSON, stdout, stderr, jsonMode)
	}
	page, err := st.Gap(ctx, *sep, ruleset, *limit, *cursor)
	if err != nil {
		return fail(stderr, jsonMode, "gap", err)
	}
	rows := page.Contracts
	if cfg.JSON {
		b, err := json.MarshalIndent(gapOutput{SEP: *sep, Tier: "inferred", RulesetVersion: ruleset,
			ParserVersion: sepmeta.ParserVersion, Count: len(rows), Contracts: rows, NextCursor: page.NextCursor}, "", "  ")
		if err != nil {
			return fail(stderr, jsonMode, "gap", err)
		}
		if _, err := fmt.Fprintln(stdout, string(b)); err != nil {
			return fail(stderr, jsonMode, "gap", err)
		}
		return exitOK
	}
	if *csvMode || *markdownMode {
		var werr error
		if *csvMode {
			werr = writeGapCSV(stdout, *sep, ruleset, rows)
		} else {
			werr = writeGapMarkdown(stdout, *sep, ruleset, rows)
		}
		if werr == nil && page.NextCursor != nil {
			_, werr = fmt.Fprintf(stderr, "next cursor: %s\n", *page.NextCursor)
		}
		if werr != nil {
			return fail(stderr, jsonMode, "gap", werr)
		}
		return exitOK
	}
	if _, err := fmt.Fprintf(stdout, "Undeclared gap for SEP-%d (inferred: interface matches %s, no SEP declared): %d contracts\n",
		*sep, ruleset, len(rows)); err != nil {
		return fail(stderr, jsonMode, "gap", err)
	}
	for _, r := range rows {
		if _, err := fmt.Fprintf(stdout, "%s  %s\n", r.ContractID, r.WasmHash); err != nil {
			return fail(stderr, jsonMode, "gap", err)
		}
	}
	if page.NextCursor != nil {
		if _, err := fmt.Fprintf(stderr, "next cursor: %s\n", *page.NextCursor); err != nil {
			return fail(stderr, jsonMode, "gap", err)
		}
	}
	return exitOK
}

// runGapOutreach groups the inferred gap and renders the suggestions. The
// output never presents a group as a declaration and never names a project:
// the index only stores contract IDs and Wasm hashes.
func runGapOutreach(ctx context.Context, st *store.Store, sep int, ruleset string, limit int, asJSON bool, stdout, stderr io.Writer, jsonMode bool) int {
	groups, totalGroups, totalContracts, err := st.GapGroups(ctx, sep, ruleset, limit)
	if err != nil {
		return fail(stderr, jsonMode, "gap", err)
	}
	out := make([]outreach.Group, 0, len(groups))
	for _, g := range groups {
		out = append(out, outreach.Group{WasmHash: g.WasmHash, OKCount: g.OKCount, Contracts: g.Contracts})
	}
	out = outreach.GroupOutputs(sep, ruleset, out)
	if asJSON {
		b, err := json.MarshalIndent(outreachOutput{SEP: sep, Tier: "inferred", RulesetVersion: ruleset,
			ParserVersion: sepmeta.ParserVersion, Groups: out, TotalGroups: totalGroups, TotalContracts: totalContracts}, "", "  ")
		if err != nil {
			return fail(stderr, jsonMode, "gap", err)
		}
		if _, err := fmt.Fprintln(stdout, string(b)); err != nil {
			return fail(stderr, jsonMode, "gap", err)
		}
		return exitOK
	}
	if _, err := io.WriteString(stdout, outreach.Markdown(sep, ruleset, out, totalGroups, totalContracts)); err != nil {
		return fail(stderr, jsonMode, "gap", err)
	}
	return exitOK
}

func countTrue(values ...bool) int {
	n := 0
	for _, v := range values {
		if v {
			n++
		}
	}
	return n
}

// gapTier is the label every gap format carries: these contracts declare
// nothing, so what is known about them is inferred (CLAUDE.md §5.6).
const gapTier = "inferred"

// writeGapCSV prints one header row and one row per contract. Every row
// repeats the tier label and ruleset version, so a row pasted alone still
// says it is inferred and which rules produced it.
func writeGapCSV(out io.Writer, sep int, ruleset string, rows []store.GapRow) error {
	w := csv.NewWriter(out)
	if err := w.Write([]string{"sep", "tier", "ruleset_version", "parser_version", "contract_id", "wasm_hash", "ok_count"}); err != nil {
		return err
	}
	for _, r := range rows {
		if err := w.Write([]string{fmt.Sprint(sep), gapTier, ruleset, sepmeta.ParserVersion, r.ContractID, r.WasmHash, fmt.Sprint(r.OKCount)}); err != nil {
			return err
		}
	}
	w.Flush()
	return w.Error()
}

// writeGapMarkdown prints a heading that names the gap as inferred, the
// ruleset and parser versions, and a table of contracts.
func writeGapMarkdown(out io.Writer, sep int, ruleset string, rows []store.GapRow) error {
	if _, err := fmt.Fprintf(out, "## Undeclared gap for SEP-%d (%s)\n\nInferred: interface matches `%s`, no SEP declared. Parser `%s`. %d contracts.\n\n",
		sep, gapTier, ruleset, sepmeta.ParserVersion, len(rows)); err != nil {
		return err
	}
	if _, err := io.WriteString(out, "| Contract | Wasm hash | OK checks | Tier | Ruleset |\n| --- | --- | ---: | --- | --- |\n"); err != nil {
		return err
	}
	for _, r := range rows {
		if _, err := fmt.Fprintf(out, "| `%s` | `%s` | %d | %s | `%s` |\n", r.ContractID, r.WasmHash, r.OKCount, gapTier, ruleset); err != nil {
			return err
		}
	}
	return nil
}
