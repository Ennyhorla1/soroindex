package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Soroban-CII/soroindex/internal/claims"
	"github.com/Soroban-CII/soroindex/internal/clierr"
	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/ingest"
	"github.com/Soroban-CII/soroindex/internal/match"
	"github.com/Soroban-CII/soroindex/internal/rpc"
	"github.com/Soroban-CII/soroindex/internal/store"
	indexsync "github.com/Soroban-CII/soroindex/internal/sync"
	"github.com/Soroban-CII/soroindex/rules"
)

func init() {
	commands["sync"] = command{
		summary: "seed the index, sync ledgers or recompute matches",
		run:     runSync,
	}
}

// syncFlags are the flags only sync takes, registered once so `config check`
// accepts exactly the keys sync does.
type syncFlags struct {
	seed             *string
	allowInvocation  *bool
	recompute        *bool
	refetchFunctions *bool
	threshold        *float64
	start            *uint64
	stop             *uint64
	until            *uint64
	follow           *bool
	interval         *time.Duration
	verifyURL        *string
}

func registerSyncFlags(fs *flag.FlagSet) syncFlags {
	return syncFlags{
		seed:             fs.String("seed", "", "CSV of contract_id[,wasm_hash] to seed from (e.g. the Hubble Q2 export)"),
		allowInvocation:  fs.Bool("allow-invocation", false, "run claim sources that simulate contract calls (none ship by default)"),
		recompute:        fs.Bool("recompute", false, "re-run the matcher for Wasm whose stored ruleset_version differs from the loaded rules (no network)"),
		refetchFunctions: fs.Bool("refetch-functions", false, "re-fetch wasm with a spec but no stored functions_json (analyzed before migration 0002)"),
		threshold:        fs.Float64("partial-threshold", match.DefaultPartialThreshold, "match.partial_threshold"),
		start:            fs.Uint64("start-ledger", 0, "first ledger to index on an unseeded database"),
		stop:             fs.Uint64("stop-ledger", 0, "stop after committing this ledger; 0 means no limit (must be >= start-ledger when both are set)"),
		until:            fs.Uint64("until-ledger", 0, "sync up to and including this ledger, then exit 0; nothing past it is written (cannot be combined with --follow or --stop-ledger, and must not be below last_ledger)"),
		follow:           fs.Bool("follow", false, "poll for new ledgers after catching up"),
		interval:         fs.Duration("interval", 5*time.Second, "poll interval when following"),
		verifyURL:        fs.String("verify-url", "", "secondary RPC URL to cross-check ledger hashes against the primary (must serve the same network)"),
	}
}

// validate applies the sync ledger range and interval rules. sync and
// `config check` share it, so a bad pair is found before a deploy.
func (f syncFlags) validate(fs *flag.FlagSet) error {
	if *f.start > uint64(^uint32(0)) || (*f.start == 0 && wasSet(fs, "start-ledger")) || *f.interval <= 0 {
		return clierr.Newf("bad_request", "start-ledger must be 1..4294967295 and interval must be positive")
	}
	if *f.stop > uint64(^uint32(0)) || (*f.stop == 0 && wasSet(fs, "stop-ledger")) {
		return clierr.Newf("bad_request", "stop-ledger must be 1..4294967295")
	}
	if *f.stop > 0 && *f.start > 0 && *f.stop < *f.start {
		return clierr.Newf("bad_request", "--stop-ledger %d must not be less than --start-ledger %d", *f.stop, *f.start)
	}
	if *f.refetchFunctions && !*f.recompute {
		return clierr.Newf("bad_request", "--refetch-functions needs --recompute")
	}
	if *f.until > uint64(^uint32(0)) || (*f.until == 0 && wasSet(fs, "until-ledger")) {
		return clierr.Newf("bad_request", "until-ledger must be 1..4294967295")
	}
	if *f.until > 0 {
		switch {
		case *f.follow:
			return clierr.Newf("bad_request", "--until-ledger cannot be combined with --follow")
		case *f.stop > 0:
			return clierr.Newf("bad_request", "--until-ledger cannot be combined with --stop-ledger")
		case *f.start > 0 && *f.until < *f.start:
			return clierr.Newf("bad_request", "--until-ledger %d must not be less than --start-ledger %d", *f.until, *f.start)
		}
	}
	return nil
}

// needsRPC reports whether this run talks to the network: seeding,
// following ledgers, or re-fetching Wasm analyzed before migration 0002.
func (f syncFlags) needsRPC() bool {
	return *f.seed != "" || f.incremental() || *f.refetchFunctions
}

// incremental reports whether this run follows ledgers, which needs RPC.
func (f syncFlags) incremental() bool {
	return *f.seed == "" && !*f.recompute || *f.start != 0 || *f.follow || *f.until != 0
}

// runSync implements the seed and recompute paths of CLAUDE.md §5.9:
//
//	sep47idx sync --network <n> --seed <file>
//	sep47idx sync --network <n> --recompute
func runSync(args []string, stdout, stderr io.Writer) int {
	jsonMode := jsonRequested(args)
	flags := newFlagSet("sync", stderr, jsonMode)
	resolve := config.RegisterCommon(flags)
	resolveLimits := config.RegisterLimits(flags)
	pragmas := registerPragmaFlags(flags)
	sf := registerSyncFlags(flags)
	seed, allowInvocation, recompute, refetchFunctions, threshold := sf.seed, sf.allowInvocation, sf.recompute, sf.refetchFunctions, sf.threshold
	start, stop, until, follow, interval, verifyURL := sf.start, sf.stop, sf.until, sf.follow, sf.interval, sf.verifyURL
	if err := parse(flags, args); err != nil {
		return readExit("sync", err, stderr, jsonMode)
	}
	cfg, err := resolve()
	if err != nil {
		return fail(stderr, jsonMode, "sync", err)
	}
	// Limits are validated before the database is opened or a ledger is
	// read, so an out-of-range value stops the command rather than
	// surfacing part-way through an ingest.
	limits, err := resolveLimits()
	if err != nil {
		return fail(stderr, jsonMode, "sync", err)
	}
	if flags.NArg() != 0 {
		return fail(stderr, jsonMode, "sync", clierr.Newf("bad_request", "positional arguments are not accepted"))
	}
	if err := sf.validate(flags); err != nil {
		return fail(stderr, jsonMode, "sync", err)
	}
	if *until > 0 {
		// --until-ledger is --stop-ledger that refuses to run when the
		// index is already past it; validate ruled out using both.
		*stop = *until
	}
	incremental := sf.incremental()
	log := slog.New(slog.NewJSONHandler(stderr, nil))
	ctx, cancelSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancelSig()

	// Recompute alone needs no network; seeding, following and
	// --refetch-functions do.
	var client ingest.RPC
	if sf.needsRPC() {
		if err := cfg.RequireRPC(); err != nil {
			return fail(stderr, jsonMode, "sync", clierr.Newf("bad_request", "%v", err))
		}
		c, err := newRPC(cfg, log)
		if err != nil {
			return fail(stderr, jsonMode, "sync", err)
		}
		n, err := c.GetNetwork(ctx)
		if err != nil {
			return fail(stderr, jsonMode, "sync", fmt.Errorf("getNetwork: %w", err))
		}
		if n.Passphrase != cfg.Network.Passphrase {
			return fail(stderr, jsonMode, "sync", clierr.Newf("network_mismatch", "RPC %s serves %q, not %s", cfg.RedactedRPCURL(), n.Passphrase, cfg.Network.Name))
		}
		client = c
	}
	ruleFiles, err := match.LoadRules(rules.FS)
	if err != nil {
		return fail(stderr, jsonMode, "sync", fmt.Errorf("rules: %w", err))
	}
	// The historical rule files resolve the matched_version stored with
	// each verdict, the same value the API and detail commands report.
	versions, err := match.LoadVersions(rules.FS, ruleFiles)
	if err != nil {
		return fail(stderr, jsonMode, "sync", fmt.Errorf("rules: %w", err))
	}
	if err := os.MkdirAll(filepath.Dir(cfg.DB), 0o750); err != nil {
		return fail(stderr, jsonMode, "sync", err)
	}
	st, err := store.Open(ctx, cfg.DB, store.Options{Passphrase: cfg.Network.Passphrase, Pragmas: pragmas()})
	if err != nil {
		return fail(stderr, jsonMode, "sync", err)
	}
	defer func() { _ = st.Close() }() // close error after a completed seed carries nothing actionable

	// The limits this run parses with are recorded next to rpc_url: with the
	// seed, and in each batch transaction when following ledgers. They are
	// never written before work begins, so the retention-gap path still
	// writes nothing (CLAUDE.md §5.9). sync_state is a key/value table, so
	// a new key is data, not a schema change.
	limitsJSON, err := limits.JSON()
	if err != nil {
		return fail(stderr, jsonMode, "sync", err)
	}

	parserLimits := limits.Sepmeta()
	budget := ingest.XDRBudget{MaxBase64Len: limits.MaxXDRBase64Bytes, MaxDepth: parserLimits.MaxXDRDepth, MaxWasmBytes: parserLimits.MaxWasmBytes}
	reg := claims.Default(parserLimits)
	reg.AllowInvocation = *allowInvocation
	ix := &ingest.Indexer{Store: st, Rules: ruleFiles, Matcher: match.Matcher{PartialThreshold: *threshold}.WithRules(ruleFiles),
		Limits: parserLimits, XDR: budget, Claims: reg, Log: log, Now: time.Now, Concurrency: cfg.Concurrency, Versions: versions.Highest}
	if client != nil {
		ix.RPC = client
		if *seed != "" {
			if err := st.SetState(ctx, store.KeyRPCURL, cfg.RedactedRPCURL()); err != nil {
				return fail(stderr, jsonMode, "sync", err)
			}
			if err := st.SetState(ctx, store.KeyLimits, limitsJSON); err != nil {
				return fail(stderr, jsonMode, "sync", err)
			}
			if code := runSeed(ctx, ix, *seed, stdout, stderr, jsonMode); code != exitOK {
				return code
			}
		}
	}
	if *recompute {
		var refetch bool
		if *refetchFunctions {
			refetch = true
		}
		rs, err := ix.Recompute(ctx, refetch)
		if err != nil {
			return fail(stderr, jsonMode, "sync", fmt.Errorf("recompute: %w", err))
		}
		if _, err := fmt.Fprintf(stdout, "recompute: %d recomputed, %d no_spec, %d need a re-fetch (analyzed before migration 0002), %d archived before parsing, %d matched versions refreshed\n",
			rs.Recomputed, rs.NoSpec, rs.NeedsRefetch, rs.NeverParsed, rs.VersionsRefreshed); err != nil {
			return fail(stderr, jsonMode, "sync", err)
		}
	}
	if incremental {
		loop := indexsync.Loop{Store: st, Source: &ingest.LedgerSource{RPC: client, MetaLimits: budget.LedgerMeta()}, Apply: ix.ApplyLedger,
			RetryWasmFetches: ix.RetryWasmFetches, Prefetch: ix.PrefetchBatch, Log: log,
			StartLedger: uint32(*start), StopLedger: uint32(*stop), StrictStop: *until > 0, Follow: *follow, Interval: *interval} // #nosec G115 -- checked above
		loop.Apply = func(ctx context.Context, tx *store.Tx, facts ingest.ContractFacts) error {
			if err := tx.SetState(ctx, store.KeyRPCURL, cfg.RedactedRPCURL()); err != nil {
				return err
			}
			if err := tx.SetState(ctx, store.KeyLimits, limitsJSON); err != nil {
				return err
			}
			if _, err := tx.State(ctx, store.KeyRulesetVersions); errors.Is(err, store.ErrNotFound) {
				var versions []string
				for _, rule := range ix.Rules {
					versions = append(versions, rule.RulesetVersion)
				}
				if err := tx.SetState(ctx, store.KeyRulesetVersions, strings.Join(versions, ",")); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
			return ix.ApplyLedger(ctx, tx, facts)
		}
		if rc, ok := client.(interface{ RetryCount() int64 }); ok {
			loop.RetryCounter = rc.RetryCount
		}
		loop.Progress = func(last, latest uint32, caught bool, m indexsync.BatchMetrics) {
			if caught {
				log.InfoContext(ctx, "sync progress",
					"last_ledger", last, "latest_ledger", latest, "lag", latest-last, "caught_up", true)
			} else {
				log.InfoContext(ctx, "sync progress",
					"last_ledger", last, "latest_ledger", latest, "lag", latest-last, "caught_up", false,
					"batch_duration_ms", m.Duration.Milliseconds(),
					"facts_processed", m.FactsProcessed,
					"rpc_retries", m.RPCRetries)
			}
		}
		if *verifyURL != "" {
			vc, verr := rpc.New(rpc.Config{URL: *verifyURL, Timeout: cfg.RPCTimeout, Concurrency: cfg.Concurrency, Logger: log})
			if verr != nil {
				return fail(stderr, jsonMode, "sync", fmt.Errorf("verify-url: %w", verr))
			}
			vn, verr := vc.GetNetwork(ctx)
			if verr != nil {
				return fail(stderr, jsonMode, "sync", fmt.Errorf("verify-url getNetwork: %w", verr))
			}
			if vn.Passphrase != cfg.Network.Passphrase {
				return fail(stderr, jsonMode, "sync", clierr.Newf("network_mismatch", "verify-url serves %q, not %s", vn.Passphrase, cfg.Network.Name))
			}
			vs := &ingest.LedgerSource{RPC: vc}
			loop.VerifyBatch = func(vctx context.Context, b ingest.Batch) error {
				return verifyHashes(vctx, vs, b)
			}
		}
		if err := loop.Run(ctx); err != nil {
			// SIGINT/SIGTERM cancel ctx. Each batch commits in one transaction
			// and last_ledger moves with it, so a cancelled run leaves a
			// consistent index and is a requested stop, not a failure.
			if ctx.Err() != nil && errors.Is(err, context.Canceled) {
				log.InfoContext(context.Background(), "sync stopped by signal", "reason", "signal")
				return exitOK
			}
			return fail(stderr, jsonMode, "sync", err)
		}
	}
	return exitOK
}

func wasSet(fs *flag.FlagSet, name string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}

func runSeed(ctx context.Context, ix *ingest.Indexer, seed string, stdout, stderr io.Writer, jsonMode bool) int {
	if err := recordRulesetsIfUnset(ctx, ix.Store, ix.Rules); err != nil {
		return fail(stderr, jsonMode, "sync", err)
	}
	f, err := os.Open(seed) // #nosec G304 -- operator-supplied seed path
	if err != nil {
		return fail(stderr, jsonMode, "sync", clierr.Newf("bad_request", "%v", err))
	}
	defer func() { _ = f.Close() }() // read-only
	res, err := ix.Seed(ctx, ingest.SeedFileSource{R: f})
	if err != nil {
		return fail(stderr, jsonMode, "sync", err)
	}
	if _, err := fmt.Fprintf(stdout, "seeded %d of %d contracts (%d not found, %d archived, %d hash hints differed); fetched %d wasm; last_ledger %d\n",
		res.Seeded, res.Requested, res.NotFound, res.Archived, res.HintMismatch, res.WasmFetched, res.LastLedger); err != nil {
		return fail(stderr, jsonMode, "sync", err)
	}
	return exitOK
}

// verifyHashes fetches the same ledger range from a secondary source and
// returns an error if any hash differs from the primary batch. Write nothing
// is guaranteed by the caller: VerifyBatch runs before commit.
func verifyHashes(ctx context.Context, s *ingest.LedgerSource, b ingest.Batch) error {
	if len(b.Hashes) == 0 {
		return nil
	}
	sb, err := s.Fetch(ctx, b.From)
	if err != nil {
		return fmt.Errorf("verify-url fetch from %d: %w", b.From, err)
	}
	for i, h := range b.Hashes {
		if i >= len(sb.Hashes) {
			return fmt.Errorf("verify-url returned only %d ledgers, primary returned %d", len(sb.Hashes), len(b.Hashes))
		}
		if h != sb.Hashes[i] {
			return fmt.Errorf("ledger %d hash mismatch: primary %s, secondary %s",
				b.From+uint32(i), h, sb.Hashes[i]) // #nosec G115 -- i < 200
		}
	}
	return nil
}

// recordRulesetsIfUnset records the loaded ruleset versions in a fresh
// database. Once set, only --recompute changes them, because only it brings
// every stored match up to the loaded rules.
func recordRulesetsIfUnset(ctx context.Context, st *store.Store, rf []match.RuleFile) error {
	if _, err := st.State(ctx, store.KeyRulesetVersions); err == nil {
		return nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	var versions []string
	for _, r := range rf {
		versions = append(versions, r.RulesetVersion)
	}
	return st.SetState(ctx, store.KeyRulesetVersions, strings.Join(versions, ","))
}
