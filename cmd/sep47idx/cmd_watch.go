package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Soroban-CII/soroindex/internal/clierr"
	"github.com/Soroban-CII/soroindex/internal/store"
	"github.com/Soroban-CII/soroindex/pkg/client"
)

func init() {
	commands["watch"] = command{
		summary: "follow contract upgrades on a running server",
		run:     runWatch,
	}
}

// watchLookupTimeout bounds each request that looks up a Wasm's claims. The
// stream itself has no overall timeout: it lives until the operator stops it.
const watchLookupTimeout = 10 * time.Second

// watchConfig is what runWatch collects from flags and hands to the loop.
type watchConfig struct {
	server     string
	network    string
	filter     client.UpgradeFilter
	since      uint32
	jsonMode   bool
	delay      time.Duration
	maxRetries int
	maxEvents  int
}

// runWatch follows /v1/events/upgrades of a running server and prints each
// upgrade with the change in claims it brings. It reconnects with
// Last-Event-ID after a dropped connection, and Ctrl-C (or SIGTERM) ends it
// with exit status 0.
func runWatch(args []string, stdout, stderr io.Writer) int {
	jsonMode := jsonRequested(args)
	fs := newFlagSet("watch", stderr, jsonMode)
	server := fs.String("server", "http://127.0.0.1:8080", "base URL of a running sep47idx serve (env SEP47IDX_SERVER)")
	network := fs.String("network", "", "network header to send, for a server that serves several; empty sends none")
	contracts := fs.String("contract", "", "comma-separated contract IDs; only their upgrades are followed")
	seps := fs.String("sep", "", "comma-separated SEP numbers; only upgrades that change a claim or inferred status for one of them")
	since := fs.Uint("since", 0, "start after this ledger; 0 follows from the server's oldest change")
	delay := fs.Duration("reconnect-delay", 5*time.Second, "wait before reconnecting after the stream ends or fails")
	maxRetries := fs.Int("max-retries", 0, "give up after this many reconnects in a row without an event; 0 retries forever")
	maxEvents := fs.Int("max-events", 0, "stop after printing this many upgrades; 0 runs until interrupted")
	// Read by jsonRequested before parsing; defined so --json is accepted.
	fs.Bool("json", false, "print one JSON object per upgrade per line (env SEP47IDX_JSON)")
	if v, ok := os.LookupEnv("SEP47IDX_SERVER"); ok && v != "" {
		_ = fs.Set("server", v)
	}
	if err := parse(fs, args); err != nil {
		return readExit("watch", err, stderr, jsonMode)
	}
	if fs.NArg() != 0 {
		return readExit("watch", clierr.Newf("bad_request", "takes no positional arguments; use --contract"), stderr, jsonMode)
	}
	cfg, err := newWatchConfig(*server, *network, *contracts, *seps, *since, *delay, *maxRetries, *maxEvents, jsonMode)
	if err != nil {
		return readExit("watch", err, stderr, jsonMode)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := watch(ctx, cfg, stdout, stderr); err != nil {
		return fail(stderr, jsonMode, "watch", err)
	}
	return exitOK
}

func newWatchConfig(server, network, contracts, seps string, since uint, delay time.Duration, maxRetries, maxEvents int, jsonMode bool) (watchConfig, error) {
	u, err := url.Parse(server)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return watchConfig{}, clierr.Newf("bad_request", "--server must be an http or https URL, such as http://127.0.0.1:8080")
	}
	if since > uint(^uint32(0)) {
		return watchConfig{}, clierr.Newf("bad_request", "--since is not a ledger number")
	}
	if delay < 0 || maxRetries < 0 || maxEvents < 0 {
		return watchConfig{}, clierr.Newf("bad_request", "--reconnect-delay, --max-retries and --max-events must not be negative")
	}
	cfg := watchConfig{server: strings.TrimRight(server, "/"), network: network, since: uint32(since), jsonMode: jsonMode,
		delay: delay, maxRetries: maxRetries, maxEvents: maxEvents}
	if contracts != "" {
		// The same validation the server applies, so a typo fails here
		// instead of as a 400 from the stream.
		ids, err := store.ParseContractIDs(contracts)
		if err != nil {
			return watchConfig{}, err
		}
		cfg.filter.Contracts = ids
	}
	if seps != "" {
		list, err := store.ParseSEPs(seps)
		if err != nil {
			return watchConfig{}, err
		}
		cfg.filter.SEPs = list
	}
	return cfg, nil
}

// watchedChange is one upgrade as printed with --json: the server's event
// plus what changed in the claims, when both Wasm could be looked up.
type watchedChange struct {
	client.VersionChange
	Claims      *claimsChange `json:"claims_change,omitempty"`
	ClaimsError string        `json:"claims_error,omitempty"`
}

// claimsChange is the difference between the previous and the new Wasm of an
// upgrade: declared SEPs gained and lost, and inferred statuses that moved.
type claimsChange struct {
	DeclaredAdded   []int            `json:"declared_added"`
	DeclaredRemoved []int            `json:"declared_removed"`
	Inferred        []inferredChange `json:"inferred"`
}

// inferredChange is one SEP whose inferred status differs. An empty side
// means the Wasm has no verdict for that SEP.
type inferredChange struct {
	SEP  int    `json:"sep"`
	From string `json:"from"`
	To   string `json:"to"`
}

// diffClaims compares what two Wasm declare and what their interface matches
// infer. A nil side is a Wasm with no record (a contract's first version, or
// one that has no Wasm).
func diffClaims(prev, next *client.WasmDetail) claimsChange {
	declared := func(d *client.WasmDetail) map[int]bool {
		out := map[int]bool{}
		if d != nil {
			for _, c := range d.Claims {
				out[c.SEP] = true
			}
		}
		return out
	}
	inferred := func(d *client.WasmDetail) map[int]string {
		out := map[int]string{}
		if d != nil {
			for _, m := range d.Matches {
				out[m.SEP] = m.Status
			}
		}
		return out
	}
	change := claimsChange{DeclaredAdded: []int{}, DeclaredRemoved: []int{}, Inferred: []inferredChange{}}
	pd, nd := declared(prev), declared(next)
	for sep := range nd {
		if !pd[sep] {
			change.DeclaredAdded = append(change.DeclaredAdded, sep)
		}
	}
	for sep := range pd {
		if !nd[sep] {
			change.DeclaredRemoved = append(change.DeclaredRemoved, sep)
		}
	}
	sort.Ints(change.DeclaredAdded)
	sort.Ints(change.DeclaredRemoved)
	pi, ni := inferred(prev), inferred(next)
	seen := map[int]bool{}
	for sep, to := range ni {
		seen[sep] = true
		if pi[sep] != to {
			change.Inferred = append(change.Inferred, inferredChange{SEP: sep, From: pi[sep], To: to})
		}
	}
	for sep, from := range pi {
		if !seen[sep] {
			change.Inferred = append(change.Inferred, inferredChange{SEP: sep, From: from})
		}
	}
	sort.Slice(change.Inferred, func(i, j int) bool { return change.Inferred[i].SEP < change.Inferred[j].SEP })
	return change
}

func (c claimsChange) empty() bool {
	return len(c.DeclaredAdded) == 0 && len(c.DeclaredRemoved) == 0 && len(c.Inferred) == 0
}

// watch runs the stream until ctx ends, maxEvents upgrades were printed, or
// the server refuses the request. The stream has no timeout of its own, so it
// uses an http.Client without one; lookups of claims use a bounded client.
// A stream that ends or fails is reopened after cfg.delay with the ledger of
// the last upgrade as Last-Event-ID, so no upgrade is missed or repeated.
func watch(ctx context.Context, cfg watchConfig, stdout, stderr io.Writer) error {
	opts := func(extra ...client.Option) []client.Option {
		out := append([]client.Option{}, extra...)
		if cfg.network != "" {
			out = append(out, client.WithNetwork(cfg.network))
		}
		return out
	}
	lookups := client.NewClient(cfg.server, opts(client.WithTimeout(watchLookupTimeout))...)

	var last uint32
	printed, failures := 0, 0
	for ctx.Err() == nil {
		streamOpts := opts(client.WithHTTPClient(&http.Client{}))
		if last > 0 {
			streamOpts = append(streamOpts, client.WithLastEventID(strconv.FormatUint(uint64(last), 10)))
		}
		stream := client.NewClient(cfg.server, streamOpts...)
		gotEvent := false
		errDone := errors.New("max events reached")
		err := stream.UpgradesStreamFiltered(ctx, cfg.since, cfg.filter, func(change client.VersionChange) error {
			gotEvent = true
			last = change.Ledger
			if err := printChange(ctx, stdout, lookups, cfg.jsonMode, change); err != nil {
				return err
			}
			printed++
			if cfg.maxEvents > 0 && printed >= cfg.maxEvents {
				return errDone
			}
			return nil
		})
		switch {
		case errors.Is(err, errDone):
			return nil
		case ctx.Err() != nil:
			// Ctrl-C or SIGTERM: a clean stop, not a failure.
			if !cfg.jsonMode {
				_, _ = fmt.Fprintln(stderr, "sep47idx watch: stopped")
			}
			return nil
		}
		// An error the server answered with is the operator's to fix, and
		// retrying will not change it; anything else is the connection.
		var apiErr *client.APIError
		if errors.As(err, &apiErr) {
			return clierr.Newf("bad_request", "server refused the stream: %v", apiErr)
		}
		var write *writeError
		if errors.As(err, &write) {
			return write.err
		}
		if gotEvent {
			failures = 0
		} else {
			failures++
		}
		if cfg.maxRetries > 0 && failures > cfg.maxRetries {
			return clierr.Newf("unhealthy", "no upgrade after %d reconnects: %v", cfg.maxRetries, err)
		}
		reason := "stream ended"
		if err != nil {
			reason = err.Error()
		}
		_, _ = fmt.Fprintf(stderr, "sep47idx watch: %s; reconnecting after ledger %d in %s\n", reason, last, cfg.delay)
		select {
		case <-ctx.Done():
		case <-time.After(cfg.delay):
		}
	}
	if !cfg.jsonMode {
		_, _ = fmt.Fprintln(stderr, "sep47idx watch: stopped")
	}
	return nil
}

// writeError marks a failure to write to stdout, which no reconnect fixes.
type writeError struct{ err error }

func (e *writeError) Error() string { return e.err.Error() }
func (e *writeError) Unwrap() error { return e.err }

// printChange looks up both Wasm of the upgrade for the claims diff and
// writes the result. A failed lookup is reported in the output and does not
// stop the watch.
func printChange(ctx context.Context, w io.Writer, c *client.Client, jsonMode bool, change client.VersionChange) error {
	out := watchedChange{VersionChange: change}
	lookup := func(hash *string) (*client.WasmDetail, error) {
		if hash == nil {
			return nil, nil
		}
		lctx, cancel := context.WithTimeout(ctx, watchLookupTimeout)
		defer cancel()
		return c.GetWasm(lctx, *hash, client.WasmFilter{})
	}
	prev, errPrev := lookup(change.PreviousHash)
	next, errNext := lookup(change.NewHash)
	switch {
	case errPrev != nil:
		out.ClaimsError = fmt.Sprintf("previous Wasm: %v", errPrev)
	case errNext != nil:
		out.ClaimsError = fmt.Sprintf("new Wasm: %v", errNext)
	default:
		d := diffClaims(prev, next)
		out.Claims = &d
	}
	var err error
	if jsonMode {
		err = json.NewEncoder(w).Encode(out)
	} else {
		err = writeChange(w, out)
	}
	if err != nil {
		return &writeError{err: err}
	}
	return nil
}

func shortHash(h *string) string {
	if h == nil {
		return "none"
	}
	if len(*h) > 8 {
		return (*h)[:8]
	}
	return *h
}

func sepList(prefix string, seps []int) string {
	parts := make([]string, len(seps))
	for i, s := range seps {
		parts[i] = prefix + strconv.Itoa(s)
	}
	return strings.Join(parts, " ")
}

func statusOrNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func writeChange(w io.Writer, c watchedChange) error {
	var b strings.Builder
	fmt.Fprintf(&b, "ledger %d  %s  %s  %s -> %s", c.Ledger, c.ContractID, c.Kind, shortHash(c.PreviousHash), shortHash(c.NewHash))
	if c.ExecRef != nil {
		fmt.Fprintf(&b, "  (reference %s %s)", c.ExecRef.Owner, c.ExecRef.Tag)
	}
	b.WriteByte('\n')
	switch {
	case c.ClaimsError != "":
		fmt.Fprintf(&b, "  claims: not compared (%s)\n", c.ClaimsError)
	case c.Claims.empty():
		b.WriteString("  claims: unchanged\n")
	default:
		if len(c.Claims.DeclaredAdded)+len(c.Claims.DeclaredRemoved) > 0 {
			var parts []string
			if len(c.Claims.DeclaredAdded) > 0 {
				parts = append(parts, sepList("+", c.Claims.DeclaredAdded))
			}
			if len(c.Claims.DeclaredRemoved) > 0 {
				parts = append(parts, sepList("-", c.Claims.DeclaredRemoved))
			}
			fmt.Fprintf(&b, "  declared: %s\n", strings.Join(parts, " "))
		}
		for _, in := range c.Claims.Inferred {
			fmt.Fprintf(&b, "  inferred SEP-%d: %s -> %s\n", in.SEP, statusOrNone(in.From), statusOrNone(in.To))
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}
