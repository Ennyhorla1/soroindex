// Package api serves the read-only contract index over JSON HTTP endpoints.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/match"
	"github.com/Soroban-CII/soroindex/internal/rpc"
	"github.com/Soroban-CII/soroindex/internal/store"
	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
	"github.com/Soroban-CII/soroindex/report"
	"github.com/Soroban-CII/soroindex/rules"
)

// LatestLedger supplies live tip observations without writing the database.
type LatestLedger interface {
	GetLatestLedger(context.Context) (rpc.LatestLedger, error)
}

// Backend is one read-only network database and its live tip source.
type Backend struct {
	Store   *store.Store
	Network string
	RPC     LatestLedger
}

// Options binds one or more read-only networks to a server. Set Networks to
// serve several; Store, Network and RPC are the single-network shorthand.
type Options struct {
	Store     *store.Store
	Network   string
	RPC       LatestLedger
	Networks  map[string]Backend
	RateLimit int
	// NetworkRateLimits overrides RateLimit (requests per minute per peer
	// IP, 0 = off) for the networks it names, so a public mainnet API and a
	// testnet API in one process can carry different limits. A served
	// network it does not name uses RateLimit. Every key must be a served
	// network.
	NetworkRateLimits  map[string]int
	Rulesets           map[int]string
	CORSAllowedOrigins []string
	// CacheMaxAge is the max-age sent with index reads. Zero uses
	// DefaultCacheMaxAge; a negative value sends no-cache so every cache
	// revalidates. It should track the sync poll interval, because the index
	// cannot change faster than that.
	CacheMaxAge time.Duration
	// Metrics serves request counts and latency histograms at /metrics.
	// It is off by default: the path is not part of the fixed /v1 surface.
	Metrics bool
	// Logger receives one access line per request; nil uses slog.Default.
	Logger *slog.Logger
	// ReportFS is the Phase 0 report directory GET /v1/stats/history reads
	// (phase0.ReadHistory). nil uses report.FS, the report committed with
	// this build, so the history a server reports is the one it shipped.
	ReportFS fs.FS
	// MaxStreams caps the open GET /v1/events/upgrades streams in the whole
	// process and MaxStreamsPerIP caps them per peer IP; a request over a cap
	// gets 429 rate_limited. 0 turns a cap off.
	MaxStreams      int
	MaxStreamsPerIP int
}

// Server is an HTTP handler with bounded request contexts.
type Server struct {
	options  Options
	versions match.Versions // current and historical rule files, for matched_version
	rules    RulesResponse  // GET /v1/rules, built once from the loaded rule files
	mux      *http.ServeMux
	limiter  *ipLimiter
	backends map[string]Backend
	metrics  metrics
	streams  streamSet
	// closing is closed by CloseStreams; open streams end when they see it.
	closing      chan struct{}
	closeStreams sync.Once
}

// CloseStreams ends every open upgrade stream and makes new ones end at once.
// The serve command calls it when the HTTP server starts shutting down, since
// http.Server.Shutdown waits for handlers and a stream never returns by
// itself. It is safe to call more than once.
func (s *Server) CloseStreams() {
	s.closeStreams.Do(func() { close(s.closing) })
}

type backendKey struct{}

type gzipKey struct{}

type testTickerIntervalKeyType struct{}

// TestTickerIntervalKey shortens the ticker interval of streaming handlers
// when set in a request context. Only tests set it; this package's and
// pkg/client's tests both need it, so it is exported.
var TestTickerIntervalKey = testTickerIntervalKeyType{}

func backendFrom(ctx context.Context) Backend {
	b, _ := ctx.Value(backendKey{}).(Backend)
	return b
}

// New refuses writable stores so serving cannot migrate or modify the index.
func New(o Options) (*Server, error) {
	if o.MaxStreams < 0 || o.MaxStreamsPerIP < 0 {
		return nil, errors.New("api: stream caps must not be negative")
	}
	if o.RateLimit < 0 {
		return nil, errors.New("api: rate-limit must not be negative")
	}
	for _, origin := range o.CORSAllowedOrigins {
		if err := ValidateCORSOrigin(origin); err != nil {
			return nil, err
		}
	}
	if len(o.Networks) == 0 {
		o.Networks = map[string]Backend{o.Network: {Store: o.Store, Network: o.Network, RPC: o.RPC}}
	}
	for name, b := range o.Networks {
		if err := validateBackend(name, b); err != nil {
			return nil, err
		}
	}
	if o.ReportFS == nil {
		o.ReportFS = report.FS
	}
	for name, limit := range o.NetworkRateLimits {
		if _, ok := o.Networks[name]; !ok {
			return nil, fmt.Errorf("api: rate limit for %q, which is not served", name)
		}
		if limit < 0 {
			return nil, fmt.Errorf("api: rate limit for %s must not be negative", name)
		}
	}
	if o.Rulesets == nil {
		o.Rulesets = map[int]string{}
		loaded, err := match.LoadRules(rules.FS)
		if err != nil {
			return nil, err
		}
		for _, rule := range loaded {
			o.Rulesets[rule.SEP] = rule.RulesetVersion
		}
	}
	current, err := match.LoadRules(rules.FS)
	if err != nil {
		return nil, err
	}
	versions, err := match.LoadVersions(rules.FS, current)
	if err != nil {
		return nil, err
	}
	loaded, err := loadedRules(rules.FS, current, versions)
	if err != nil {
		return nil, err
	}
	limiter := newIPLimiter()
	s := &Server{options: o, versions: versions, rules: loaded, mux: http.NewServeMux(), backends: o.Networks, limiter: limiter, closing: make(chan struct{})}
	for _, rt := range s.routes() {
		s.mux.HandleFunc(rt.pattern, rt.handler)
	}
	s.mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "not_found", "endpoint not found")
	})
	return s, nil
}

// Query parameters each endpoint accepts, besides network, which dispatch
// removes before any handler runs. The handlers pass these lists to
// parseQuery, and the routes table below repeats them, so the OpenAPI drift
// test compares what the server really accepts with docs/openapi.yaml.
var (
	contractsQuery = []string{"ids", "implements", "implements_any", "tier", "kind", "archived", "exec_ref_owner", "limit", "cursor", "expiring_before", "sac_asset", "matched_version"}
	pageQuery      = []string{"limit", "cursor"}
	upgradesQuery  = []string{"since", "contract", "sep"}
)

// route is one registered endpoint and the query parameters it accepts.
type route struct {
	pattern string
	query   []string
	handler http.HandlerFunc
}

// routes lists every endpoint the server registers. NewServer registers
// from this table, so it cannot differ from the routes that answer.
func (s *Server) routes() []route {
	return []route{
		{"GET /v1/health", nil, s.health},
		{"GET /v1/networks", nil, s.networks},
		{"GET /v1/contracts", contractsQuery, s.contracts},
		{"GET /contracts", contractsQuery, s.contracts},
		{"GET /v1/contracts/{id}", nil, s.contract},
		{"GET /v1/contracts/{id}/history", pageQuery, s.history},
		{"GET /v1/wasm/{hash}", pageQuery, s.wasm},
		{"GET /v1/seps", pageQuery, s.seps},
		{"GET /v1/stats", nil, s.stats},
		{"GET /v1/stats/toolchains", nil, s.toolchains},
		{"GET /v1/stats/history", nil, s.statsHistory},
		{"GET /v1/rules", nil, s.rulesets},
		{"GET /v1/events/upgrades", upgradesQuery, s.upgradesSSE},
	}
}

func validateBackend(name string, b Backend) error {
	if name != "testnet" && name != "mainnet" {
		return errors.New("api: valid network required")
	}
	if b.Network != name {
		return errors.New("api: backend network does not match its key")
	}
	if b.Store == nil || !b.Store.IsReadOnly() {
		return errors.New("api: read-only store required")
	}
	return nil
}

// dispatch adds GET CORS, selects the network and bounds the request context
// before dispatching. A network query parameter is removed before handlers
// see it, so handlers that reject unknown query parameters still work. It
// returns the matched route pattern and the network served, each "" when the
// request was answered before it was known.
func (s *Server) dispatch(w http.ResponseWriter, r *http.Request) (string, string) {
	// Everything is uncacheable unless a handler's policy says otherwise:
	// errors, health, the stream and unknown paths must never be stored.
	w.Header().Set("Cache-Control", cacheNoStore)
	corsAllowed := s.setCORSHeaders(w, r)
	if r.Method == http.MethodOptions {
		if len(s.options.CORSAllowedOrigins) > 0 {
			w.Header().Add("Vary", "Access-Control-Request-Method")
			w.Header().Add("Vary", "Access-Control-Request-Headers")
			if corsAllowed {
				if requestedHeaders := r.Header.Get("Access-Control-Request-Headers"); requestedHeaders != "" {
					w.Header().Set("Access-Control-Allow-Headers", requestedHeaders)
				}
			}
		}
		w.WriteHeader(http.StatusNoContent)
		return "", ""
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET, OPTIONS")
		writeError(w, http.StatusMethodNotAllowed, "bad_request", "only GET is supported")
		return "", ""
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid query")
		return "", ""
	}
	if r.URL.Path == "/v1/networks" {
		// Network discovery spans every backend, so it takes no network
		// parameter and must work before a client knows any network name.
		// No network is chosen, so it is limited by --rate-limit in a
		// window of its own (scope "", which no network name can be) and
		// reported under no network.
		if r.URL.RawQuery != "" {
			writeError(w, http.StatusBadRequest, "bad_request", "networks takes no query parameters")
			return "", ""
		}
		if allowed, _, _ := s.limiter.allowN("", r.RemoteAddr, s.options.RateLimit, 1, time.Now()); !allowed {
			w.Header().Set("Retry-After", "60")
			writeError(w, http.StatusTooManyRequests, "rate_limited", "request limit exceeded")
			return "", ""
		}
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		s.mux.ServeHTTP(w, r.WithContext(ctx))
		return r.Pattern, ""
	}
	network := ""
	if values, ok := q["network"]; ok {
		if len(values) != 1 || values[0] == "" {
			writeError(w, http.StatusBadRequest, "bad_request", "network must be given once")
			return "", ""
		}
		network = values[0]
		q.Del("network")
		r.URL.RawQuery = q.Encode()
	}
	b, err := s.selectBackend(network)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return "", ""
	}
	limit := s.rateLimit(b.Network)
	rateLimitAllowed, rateLimitRemaining, rateLimitReset := s.limiter.allowN(b.Network, r.RemoteAddr, limit, lookupCost(r.URL.Path, q), time.Now())
	if !rateLimitAllowed {
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "request limit exceeded")
		return "", b.Network
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, backendKey{}, b)
	// Add rate limit headers when this network has a limit (limit > 0).
	if limit > 0 {
		// Set before the handler runs: headers added after the first write
		// are never sent.
		w.Header().Set("RateLimit-Limit", strconv.Itoa(limit))
		w.Header().Set("RateLimit-Remaining", strconv.Itoa(max(rateLimitRemaining, 0)))
		// Reset is whole seconds until this peer's one-minute window ends.
		w.Header().Set("RateLimit-Reset", strconv.FormatInt(max(rateLimitReset-time.Now().Unix(), 0), 10))
	}
	r = r.WithContext(ctx)
	if etagEligible(r.URL.Path) {
		s.serveTagged(w, r, b, s.mux)
		return r.Pattern, b.Network
	}
	s.mux.ServeHTTP(w, r)
	return r.Pattern, b.Network
}

func (s *Server) setCORSHeaders(w http.ResponseWriter, r *http.Request) bool {
	if len(s.options.CORSAllowedOrigins) == 0 {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		return true
	}
	w.Header().Add("Vary", "Origin")
	origins := r.Header.Values("Origin")
	if len(origins) != 1 {
		return false
	}
	for _, allowed := range s.options.CORSAllowedOrigins {
		if origins[0] == allowed {
			w.Header().Set("Access-Control-Allow-Origin", origins[0])
			w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
			return true
		}
	}
	return false
}

// ValidateCORSOrigin reports whether origin is an http(s) origin New accepts.
// It is exported so `config check` rejects what startup would.
func ValidateCORSOrigin(origin string) error {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.Hostname() == "" || strings.TrimSpace(origin) != origin || u.User != nil ||
		u.Opaque != "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("api: invalid CORS origin %q: expected an http(s) origin without a path", origin)
	}
	return nil
}

// rateLimit is the per-minute limit for one served network.
func (s *Server) rateLimit(network string) int {
	if limit, ok := s.options.NetworkRateLimits[network]; ok {
		return limit
	}
	return s.options.RateLimit
}

func (s *Server) selectBackend(network string) (Backend, error) {
	if network == "" {
		if len(s.backends) == 1 {
			for _, b := range s.backends {
				return b, nil
			}
		}
		return Backend{}, errors.New("network is required when serving more than one network")
	}
	b, ok := s.backends[network]
	if !ok {
		return Backend{}, errors.New("unknown network")
	}
	return b, nil
}

type healthResponse struct {
	Status       string `json:"status"`
	Network      string `json:"network"`
	LastLedger   uint32 `json:"last_ledger"`
	LatestLedger uint32 `json:"latest_ledger"`
	Lag          uint32 `json:"lag"`
	// LastProtocol is the protocol version last_ledger closed under, or
	// null before the first sync batch records one. Added for issue #80;
	// the fields above keep their meaning.
	LastProtocol *uint32 `json:"last_protocol"`
	Stalled      *bool   `json:"stalled,omitempty"`
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, 400, "bad_request", "health takes no query parameters")
		return
	}
	b := backendFrom(r.Context())
	state, err := b.Store.State(r.Context(), store.KeyLastLedger)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		writeError(w, 500, "internal", "cannot read sync progress")
		return
	}
	var last uint64
	if state != "" {
		last, err = strconv.ParseUint(state, 10, 32)
		if err != nil {
			writeError(w, 500, "internal", "invalid sync progress")
			return
		}
	}
	if b.RPC == nil {
		writeError(w, 503, "internal", "latest ledger unavailable")
		return
	}
	latest, err := b.RPC.GetLatestLedger(r.Context())
	if err != nil {
		writeError(w, 503, "internal", "latest ledger unavailable")
		return
	}
	if uint64(latest.Sequence) < last {
		writeError(w, 503, "internal", "RPC tip is behind the index")
		return
	}
	status := "ok"
	if last == 0 {
		status = "initializing"
	}
	resp := healthResponse{Status: status, Network: b.Network, LastLedger: uint32(last), LatestLedger: latest.Sequence, Lag: latest.Sequence - uint32(last)} // #nosec G115 -- parsed with 32-bit bound
	if last > 0 && latest.Sequence > uint32(last) {
		if tCommit, err := b.Store.LastCommitTime(r.Context()); err == nil && tCommit > 0 {
			if time.Since(time.Unix(tCommit, 0)) > 2*time.Minute {
				stalled := true
				resp.Stalled = &stalled
			}
		}
	}
	proto, ok, err := b.Store.LastProtocol(r.Context())
	if err != nil {
		writeError(w, 500, "internal", "cannot read sync progress")
		return
	}
	if ok {
		resp.LastProtocol = &proto
	}
	writeJSON(w, 200, resp)
}

// networkInfo describes one network a server serves.
type networkInfo struct {
	Network       string `json:"network"`
	Passphrase    string `json:"passphrase"`
	LastLedger    uint32 `json:"last_ledger"`
	ParserVersion string `json:"parser_version"`
}

type networksResponse struct {
	Networks []networkInfo `json:"networks"`
}

// networks lists every served network with its passphrase, the last ledger
// its index has synced (0 before the first batch) and the parser version.
// It reads only the stores, never the RPC, so it stays up when a node is down.
func (s *Server) networks(w http.ResponseWriter, r *http.Request) {
	names := make([]string, 0, len(s.backends))
	for name := range s.backends {
		names = append(names, name)
	}
	sort.Strings(names)
	resp := networksResponse{Networks: make([]networkInfo, 0, len(names))}
	for _, name := range names {
		n, err := config.NetworkByName(name)
		if err != nil {
			writeError(w, 500, "internal", "unknown network configured")
			return
		}
		state, err := s.backends[name].Store.State(r.Context(), store.KeyLastLedger)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			writeError(w, 500, "internal", "cannot read sync progress")
			return
		}
		var last uint64
		if state != "" {
			last, err = strconv.ParseUint(state, 10, 32)
			if err != nil {
				writeError(w, 500, "internal", "invalid sync progress")
				return
			}
		}
		resp.Networks = append(resp.Networks, networkInfo{Network: name, Passphrase: n.Passphrase, LastLedger: uint32(last), ParserVersion: sepmeta.ParserVersion}) // #nosec G115 -- parsed with 32-bit bound
	}
	writeJSON(w, 200, resp)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	body, err := json.Marshal(value)
	if err != nil {
		writeError(w, 500, "internal", "cannot encode response")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n')) // connection errors cannot be reported after headers
}
func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{Error: struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}{code, message}})
}

// upgradesSSE streams contract version upgrades as Server-Sent Events.
// Query parameters, validated like every other endpoint's before the stream
// starts:
//   - since: uint32 ledger number, optional; resume after this ledger.
//   - contract: comma list of contract IDs (at most store.MaxLookupIDs);
//     only upgrades of these contracts.
//   - sep: comma list of SEP numbers; only upgrades that change, for one of
//     them, whether the code declares it or its inferred status under the
//     loaded rulesets.
//
// Last-Event-ID is also supported for automatic resume and takes precedence
// over since; the filters apply to the resumed stream as to a new one.
// The stream sends events with id=<ledger> and data=<JSON VersionChange>.
// Connection limits and idle timeouts are enforced by the HTTP server settings.
func (s *Server) upgradesSSE(w http.ResponseWriter, r *http.Request) {
	// Only allow GET.
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		writeError(w, http.StatusMethodNotAllowed, "bad_request", "only GET is supported")
		return
	}
	q, err := parseQuery(r, upgradesQuery...)
	if err != nil {
		writeError(w, 400, "bad_request", "unknown, repeated or empty query parameter")
		return
	}

	// Parse since parameter (from query or Last-Event-ID header).
	since := uint32(0)
	if v := q.Get("since"); v != "" {
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			writeError(w, 400, "bad_request", "invalid since parameter")
			return
		}
		since = uint32(n)
	}
	// Last-Event-ID header takes precedence over query parameter.
	if lei := r.Header.Get("Last-Event-ID"); lei != "" {
		n, err := strconv.ParseUint(lei, 10, 32)
		if err == nil {
			since = uint32(n)
		}
	}
	filter := store.UpgradeFilter{Rulesets: s.options.Rulesets}
	if v, ok := q["contract"]; ok {
		filter.ContractIDs, err = store.ParseContractIDs(v[0])
		if err != nil {
			writeError(w, 400, "bad_request", fmt.Sprintf("contract must be a comma list of at most %d contract IDs", store.MaxLookupIDs))
			return
		}
	}
	if v, ok := q["sep"]; ok {
		filter.SEPs, err = store.ParseSEPs(v[0])
		if err != nil {
			writeError(w, 400, "bad_request", "invalid sep list")
			return
		}
	}

	b := backendFrom(r.Context())

	ip := peerIP(r.RemoteAddr)
	if !s.streams.acquire(ip, s.options.MaxStreams, s.options.MaxStreamsPerIP) {
		w.Header().Set("Retry-After", "5")
		writeError(w, http.StatusTooManyRequests, "rate_limited", "too many open streams")
		return
	}
	defer s.streams.release(ip)

	// Set SSE headers.
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", cacheNoStore)
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // Disable nginx buffering.

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, 500, "internal", "streaming not supported")
		return
	}

	// Send initial retry comment to set reconnection delay.
	_, _ = fmt.Fprintf(w, "retry: 5000\n\n")
	flusher.Flush()

	// Stream version changes.
	ctx := r.Context()
	tickerInterval := 5 * time.Second
	if v := ctx.Value(TestTickerIntervalKey); v != nil {
		if d, ok := v.(time.Duration); ok && d > 0 {
			tickerInterval = d
		}
	}
	ticker := time.NewTicker(tickerInterval)
	defer ticker.Stop()

	lastSentLedger := since
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.closing:
			return
		case <-ticker.C:
			changes, err := b.Store.VersionChangesFiltered(ctx, lastSentLedger, 1000, filter)
			if err != nil {
				// Log error but keep connection alive.
				slog.ErrorContext(ctx, "SSE version changes query failed", "error", err)
				// Still flush to reset the write deadline.
				flusher.Flush()
				continue
			}
			for _, change := range changes {
				data, err := json.Marshal(change)
				if err != nil {
					slog.ErrorContext(ctx, "SSE marshal failed", "error", err)
					continue
				}
				// Use the ledger as event ID for resume.
				_, _ = fmt.Fprintf(w, "id: %d\ndata: %s\n\n", change.Ledger, data)
				lastSentLedger = change.Ledger
			}
			flusher.Flush()
		}
	}
}
