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
	seed            *string
	allowInvocation *bool
	recompute       *bool
	threshold       *float64
	start           *uint64
	stop            *uint64
	follow          *bool
	interval        *time.Duration
	verifyURL       *string
}

func registerSyncFlags(fs *flag.FlagSet) syncFlags {
	return syncFlags{
		seed:            fs.String("seed", "", "CSV of contract_id[,wasm_hash] to seed from (e.g. the Hubble Q2 export)"),
		allowInvocation: fs.Bool("allow-invocation", false, "run claim sources that simulate contract calls (none ship by default)"),
		recompute:       fs.Bool("recompute", false, "re-run the matcher for Wasm whose stored ruleset_version differs from the loaded rules (no network)"),
		threshold:       fs.Float64("partial-threshold", match.DefaultPartialThreshold, "match.partial_threshold"),
		start:           fs.Uint64("start-ledger", 0, "first ledger to index on an unseeded database"),
		stop:            fs.Uint64("stop-ledger", 0, "stop after committing this ledger; 0 means no limit (must be >= start-ledger when both are set)"),
		follow:          fs.Bool("follow", false, "poll for new ledgers after catching up"),
		interval:        fs.Duration("interval", 5*time.Second, "poll interval when following"),
		verifyURL:       fs.String("verify-url", "", "secondary RPC URL to cross-check ledger hashes against the primary (must serve the same network)"),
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
	return nil
}

// incremental reports whether this run follows ledgers, which needs RPC.
func (f syncFlags) incremental() bool {
	return *f.seed == "" && !*f.recompute || *f.start != 0 || *f.follow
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
	sf := registerSyncFlags(flags)
	seed, allowInvocation, recompute, threshold := sf.seed, sf.allowInvocation, sf.recompute, sf.threshold
	start, stop, follow, interval, verifyURL := sf.start, sf.stop, sf.follow, sf.interval, sf.verifyURL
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
		errorf(stderr, "sep47idx sync: %v\n", err)
		return exitError
	}
	if flags.NArg() != 0 {
		return fail(stderr, jsonMode, "sync", clierr.Newf("bad_request", "positional arguments are not accepted"))
	}
	if err := sf.validate(flags); err != nil {
		return fail(stderr, jsonMode, "sync", err)
	}
	incremental := sf.incremental()
	log := slog.New(slog.NewJSONHandler(stderr, nil))
	ctx, cancelSig := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancelSig()

	// Recompute alone needs no network; seeding does.
	var client *rpc.Client
	if *seed != "" || incremental {
		if err := cfg.RequireRPC(); err != nil {
			return fail(stderr, jsonMode, "sync", clierr.Newf("bad_request", "%v", err))
		}
		c, err := rpc.New(rpc.Config{URL: cfg.RPCURL, Timeout: cfg.RPCTimeout, Concurrency: cfg.Concurrency, Logger: log, AuthHeaderName: cfg.RPCHeaderName, AuthHeaderValue: cfg.RPCHeaderValue})
		if err != nil {
			return fail(stderr, jsonMode, "sync", err)
		}
		n, err := c.GetNetwork(ctx)
		if err != nil {
			return fail(stderr, jsonMode, "sync", fmt.Errorf("getNetwork: %w", err))
		}
		if n.Passphrase != cfg.Network.Passphrase {
			return fail(stderr, jsonMode, "sync", clierr.Newf("network_mismatch", "RPC %s serves %q, not %s", cfg.RPCURL, n.Passphrase, cfg.Network.Name))
		}
		client = c
	}
	ruleFiles, err := match.LoadRules(rules.FS)
	if err != nil {
		return fail(stderr, jsonMode, "sync", fmt.Errorf("rules: %w", err))
	}
	if err := os.MkdirAll(filepath.Dir(cfg.DB), 0o750); err != nil {
		return fail(stderr, jsonMode, "sync", err)
	}
	st, err := store.Open(ctx, cfg.DB, store.Options{Passphrase: cfg.Network.Passphrase})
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
		errorf(stderr, "sep47idx sync: %v\n", err)
		return exitError
	}

	parserLimits := limits.Sepmeta()
	budget := ingest.XDRBudget{MaxBase64Len: limits.MaxXDRBase64Bytes, MaxDepth: parserLimits.MaxXDRDepth, MaxWasmBytes: parserLimits.MaxWasmBytes}
	reg := claims.Default(parserLimits)
	reg.AllowInvocation = *allowInvocation
	ix := &ingest.Indexer{Store: st, Rules: ruleFiles, Matcher: match.Matcher{PartialThreshold: *threshold},
		Limits: parserLimits, XDR: budget, Claims: reg, Log: log, Now: time.Now, Concurrency: cfg.Concurrency}
	if client != nil {
		ix.RPC = client
		if *seed != "" {
			if err := st.SetState(ctx, store.KeyRPCURL, cfg.RPCURL); err != nil {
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
		rs, err := ix.Recompute(ctx)
		if err != nil {
			return fail(stderr, jsonMode, "sync", fmt.Errorf("recompute: %w", err))
		}
		if _, err := fmt.Fprintf(stdout, "recompute: %d recomputed, %d no_spec, %d need a re-fetch (analyzed before migration 0002), %d archived before parsing\n",
			rs.Recomputed, rs.NoSpec, rs.NeedsRefetch, rs.NeverParsed); err != nil {
			return fail(stderr, jsonMode, "sync", err)
		}
	}
	if incremental {
		loop := indexsync.Loop{Store: st, Source: &ingest.LedgerSource{RPC: client, MetaLimits: budget.LedgerMeta()}, Apply: ix.ApplyLedger,
			RetryWasmFetches: ix.RetryWasmFetches, Prefetch: ix.PrefetchBatch, Log: log,
			StartLedger: uint32(*start), StopLedger: uint32(*stop), Follow: *follow, Interval: *interval} // #nosec G115 -- checked above
		loop.Apply = func(ctx context.Context, tx *store.Tx, facts ingest.ContractFacts) error {
			if err := tx.SetState(ctx, store.KeyRPCURL, cfg.RPCURL); err != nil {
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
		if client != nil {
			loop.RetryCounter = client.RetryCount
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
				errorf(stderr, "sep47idx sync: verify-url: %v\n", verr)
				return exitError
			}
			vn, verr := vc.GetNetwork(ctx)
			if verr != nil {
				errorf(stderr, "sep47idx sync: verify-url getNetwork: %v\n", verr)
				return exitError
			}
			if vn.Passphrase != cfg.Network.Passphrase {
				errorf(stderr, "sep47idx sync: verify-url serves %q, not %s\n", vn.Passphrase, cfg.Network.Name)
				return exitError
			}
			vs := &ingest.LedgerSource{RPC: vc}
			loop.VerifyBatch = func(vctx context.Context, b ingest.Batch) error {
				return verifyHashes(vctx, vs, b)
			}
		}
		if err := loop.Run(ctx); err != nil {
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
