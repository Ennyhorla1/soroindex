package main

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"

	"github.com/Soroban-CII/soroindex/internal/clierr"
	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/store"
)

func init() {
	commands["query"] = command{summary: "query current contracts by SEP and trust tier", run: runQuery}
}

func runQuery(args []string, stdout, stderr io.Writer) int {
	jsonMode := jsonRequested(args)
	fs := newFlagSet("query", stderr, jsonMode)
	resolve := config.RegisterCommon(fs)
	all := fs.String("implements", "", "comma-separated SEPs required together (AND)")
	anySEPs := fs.String("implements-any", "", "comma-separated alternative SEPs (OR)")
	tier := fs.String("tier", "declared", "declared, inferred, verified or protocol")
	kind := fs.String("kind", "", "wasm, wasm_ref or sac")
	limit := fs.Int("limit", 50, "page size, 1..500")
	cursor := fs.String("cursor", "", "opaque continuation cursor")
	csvMode := fs.Bool("csv", false, "write CSV")
	jsonlMode := fs.Bool("jsonl", false, "write one JSON object per line (JSONL)")
	allPages := fs.Bool("all", false, "export all remaining pages (requires --csv or --jsonl)")
	matchedVersion := fs.String("matched-version", "", "only contracts whose newest implemented version of a SEP is this ruleset version, e.g. sep41-v0.5.2; inferred tier, the default when --tier is not set")
	if err := parse(fs, args); err != nil {
		return readExit("query", err, stderr, jsonMode)
	}
	cfg, err := resolve()
	if err != nil {
		return readExit("query", err, stderr, jsonMode)
	}
	multiMode := (*csvMode && *jsonlMode) || ((*csvMode || *jsonlMode) && cfg.JSON)
	if fs.NArg() != 0 || *limit < 1 || *limit > 500 || multiMode || (*allPages && !*csvMode && !*jsonlMode) {
		return readExit("query", clierr.Newf("bad_request", "unexpected argument, invalid limit or conflicting output flags or --all without --csv/--jsonl"), stderr, jsonMode)
	}
	seps, err := store.ParseSEPs(*all)
	if err != nil {
		return readExit("query", err, stderr, jsonMode)
	}
	alternatives, err := store.ParseSEPs(*anySEPs)
	if err != nil {
		return readExit("query", err, stderr, jsonMode)
	}
	tierValue, matchedSEP := *tier, 0
	if *matchedVersion != "" {
		// Checked against the rule files this binary ships, as the API does.
		versions, err := ruleVersions()
		if err != nil {
			return readExit("query", err, stderr, jsonMode)
		}
		sep, ok := versions.SEPOf(*matchedVersion)
		if !ok {
			return readExit("query", clierr.Newf("bad_request", "--matched-version must be a SEP version this binary has a rule file for, such as sep41-v0.5.2"), stderr, jsonMode)
		}
		matchedSEP = sep
		if !wasSet(fs, "tier") {
			// The store defaults an empty tier to inferred for this filter;
			// an explicit --tier (flag, env or file) is passed on and checked.
			tierValue = ""
		}
	}
	err = readIndex(cfg, func(ctx context.Context, s *store.Store, rulesets map[int]string) error {
		filter := store.Filter{Implements: seps, ImplementsAny: alternatives, Tier: tierValue, Kind: *kind, Limit: *limit, Cursor: *cursor, Rulesets: rulesets,
			MatchedVersion: *matchedVersion, MatchedVersionSEP: matchedSEP}
		page, err := s.Contracts(ctx, filter)
		if err != nil {
			return err
		}
		// An empty first page means the filter matched nothing.  Scripts
		// branch on exit code 2 (not_found) rather than parsing the output.
		if len(page.Contracts) == 0 {
			return clierr.Newf("not_found", "no contracts match the filter")
		}
		if cfg.JSON {
			return jsonOutput(stdout, page)
		}
		if *csvMode {
			if err = exportQueryCSV(ctx, stdout, page, filter, *allPages, s.Contracts); err != nil {
				return err
			}
			if *allPages {
				return nil
			}
		} else if *jsonlMode {
			if err = exportQueryJSONL(ctx, stdout, page, filter, *allPages, s.Contracts); err != nil {
				return err
			}
			if *allPages {
				return nil
			}
		} else {
			if _, err = fmt.Fprintf(stdout, "Tier: %s; %d contracts on this page\n", page.Tier, len(page.Contracts)); err != nil {
				return err
			}
			for _, c := range page.Contracts {
				hash := "unresolved"
				if c.WasmHash != nil {
					hash = *c.WasmHash
				}
				if c.Kind == "sac" {
					hash = "protocol"
				}
				if _, err = fmt.Fprintf(stdout, "%s  %s  %s\n", c.ID, c.Kind, hash); err != nil {
					return err
				}
			}
		}
		if page.NextCursor != nil {
			_, err = fmt.Fprintf(stderr, "next cursor: %s\n", *page.NextCursor)
		}
		return err
	})
	return readExit("query", err, stderr, jsonMode)
}

// exportQueryJSONL writes one contract JSON object per line, flushing each page
// before fetching its successor. Each line is a self-contained JSON object.
func exportQueryJSONL(ctx context.Context, out io.Writer, page store.Page, filter store.Filter, all bool, query func(context.Context, store.Filter) (store.Page, error)) error {
	enc := json.NewEncoder(out)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, c := range page.Contracts {
			if err := enc.Encode(c); err != nil {
				return err
			}
		}
		if !all || page.NextCursor == nil {
			return nil
		}
		filter.Cursor = *page.NextCursor
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("JSONL export before cursor %q: %w", filter.Cursor, err)
		}
		var err error
		page, err = query(ctx, filter)
		if err != nil {
			return fmt.Errorf("JSONL export before cursor %q: %w", filter.Cursor, err)
		}
	}
}

// exportQueryCSV flushes each bounded page before fetching its successor.
// Each query observes its own database state; this is not a cross-page snapshot.
func exportQueryCSV(ctx context.Context, out io.Writer, page store.Page, filter store.Filter, all bool, query func(context.Context, store.Filter) (store.Page, error)) error {
	w := csv.NewWriter(out)
	if err := w.Write(store.ContractCSVHeader()); err != nil {
		return err
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		for _, c := range page.Contracts {
			if err := w.Write(store.ContractCSVRecord(c, page.Tier)); err != nil {
				return err
			}
		}
		w.Flush()
		if err := w.Error(); err != nil {
			return err
		}
		if !all || page.NextCursor == nil {
			return nil
		}
		filter.Cursor = *page.NextCursor
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("CSV export before cursor %q: %w", filter.Cursor, err)
		}
		var err error
		page, err = query(ctx, filter)
		if err != nil {
			return fmt.Errorf("CSV export before cursor %q: %w", filter.Cursor, err)
		}
	}
}
