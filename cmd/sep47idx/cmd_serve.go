package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Soroban-CII/soroindex/internal/api"
	"github.com/Soroban-CII/soroindex/internal/clierr"
	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/rpc"
	"github.com/Soroban-CII/soroindex/internal/store"
)

func init() {
	commands["serve"] = command{summary: "serve the index through the read-only JSON API", run: runServe}
}

func runServe(args []string, stdout, stderr io.Writer) int {
	jsonMode := jsonRequested(args)
	fs := newFlagSet("serve", stderr, jsonMode)
	resolve := config.RegisterCommon(fs)
	pragmas := registerPragmaFlags(fs)
	sf := registerServeFlags(fs)
	addr, rate, metrics := sf.addr, sf.rate, sf.metrics
	readHeaderTimeout, readTimeout, writeTimeout, idleTimeout := sf.readHeaderTimeout, sf.readTimeout, sf.writeTimeout, sf.idleTimeout
	maxHeaderBytes, waitForDB := sf.maxHeaderBytes, sf.waitForDB
	if err := parse(fs, args); err != nil {
		return readExit("serve", err, stderr, jsonMode)
	}
	cfg, err := resolve()
	if err != nil {
		return readExit("serve", err, stderr, jsonMode)
	}
	if fs.NArg() != 0 || *rate < 0 {
		return readExit("serve", clierr.Newf("bad_request", "invalid rate-limit or positional arguments"), stderr, jsonMode)
	}
	allowedOrigins, networkLimits, err := sf.validate()
	if err != nil {
		return readExit("serve", err, stderr, jsonMode)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	observe := observability{pragmas: pragmas(), maxStreams: *sf.maxStreams, maxStreamsPerIP: *sf.maxStreamsPerIP, metrics: *metrics, cacheMaxAge: sf.apiCacheMaxAge(), logger: slog.New(slog.NewJSONHandler(stderr, nil)), networkRateLimits: networkLimits}
	var handler http.Handler
	label := cfg.Network.Name
	var cleanup func()
	if config.IsNetworkMap(cfg.DB) {
		if wasSet(fs, "network") {
			return readExit("serve", clierr.Newf("bad_request", "--network cannot be combined with a multi-network --db"), stderr, jsonMode)
		}
		handler, cleanup, err = multiNetworkHandler(ctx, cfg, *rate, allowedOrigins, observe)
		label = cfg.DB
	} else {
		handler, cleanup, err = singleNetworkHandler(ctx, cfg, *rate, *waitForDB, allowedOrigins, observe)
	}
	if err != nil {
		return readExit("serve", err, stderr, jsonMode)
	}
	defer cleanup()
	listener, err := net.Listen("tcp", *addr) // #nosec G102 -- operator explicitly chooses the listen address
	if err != nil {
		return readExit("serve", err, stderr, jsonMode)
	}
	defer func() { _ = listener.Close() }()
	if _, err = fmt.Fprintf(stdout, "serving %s read-only on %s\n", label, listener.Addr()); err != nil {
		return readExit("serve", err, stderr, jsonMode)
	}
	return readExit("serve", serveHTTP(ctx, listener, handler, *readHeaderTimeout, *readTimeout, *writeTimeout, *idleTimeout, *maxHeaderBytes), stderr, jsonMode)
}

// observability is the access-log, metrics and per-network rate-limit
// setting shared by both handlers.
type observability struct {
	// pragmas tunes every read-only database connection serve opens.
	pragmas           store.Pragmas
	metrics           bool
	cacheMaxAge       time.Duration // api.Options.CacheMaxAge
	logger            *slog.Logger
	networkRateLimits map[string]int
	maxStreams        int
	maxStreamsPerIP   int
}

func singleNetworkHandler(ctx context.Context, cfg config.Common, rate int, waitForDB time.Duration, corsAllowedOrigins []string, obs observability) (http.Handler, func(), error) {
	if err := cfg.RequireRPC(); err != nil {
		return nil, nil, err
	}
	s, err := openReadOnlyWithWaitPragmas(ctx, cfg.DB, cfg.Network.Passphrase, waitForDB, obs.pragmas)
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { _ = s.Close() }
	client, err := newRPC(cfg, nil)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	// Verify the provider's network before using its live tip for health reports.
	network, err := client.GetNetwork(ctx)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	if network.Passphrase != cfg.Network.Passphrase {
		cleanup()
		return nil, nil, clierr.Newf("network_mismatch", "RPC network does not match %s", cfg.Network.Name)
	}
	h, err := api.New(api.Options{Store: s, Network: cfg.Network.Name, RPC: client, RateLimit: rate, NetworkRateLimits: obs.networkRateLimits, MaxStreams: obs.maxStreams, MaxStreamsPerIP: obs.maxStreamsPerIP, CORSAllowedOrigins: corsAllowedOrigins, Metrics: obs.metrics, CacheMaxAge: obs.cacheMaxAge, Logger: obs.logger})
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return h, cleanup, nil
}

func openReadOnlyWithWait(ctx context.Context, dbPath, passphrase string, wait time.Duration) (*store.Store, error) {
	return openReadOnlyWithWaitPragmas(ctx, dbPath, passphrase, wait, store.Pragmas{})
}

func openReadOnlyWithWaitPragmas(ctx context.Context, dbPath, passphrase string, wait time.Duration, pragmas store.Pragmas) (*store.Store, error) {
	if wait <= 0 {
		return store.Open(ctx, dbPath, store.Options{Passphrase: passphrase, ReadOnly: true, Pragmas: pragmas})
	}
	deadline := time.Now().Add(wait)
	for {
		var err error
		if _, statErr := os.Stat(dbPath); statErr == nil {
			var s *store.Store
			s, err = store.Open(ctx, dbPath, store.Options{Passphrase: passphrase, ReadOnly: true, Pragmas: pragmas})
			if err == nil {
				return s, nil
			}
		} else {
			err = statErr
		}
		retryable := errors.Is(err, store.ErrReadOnlyUninitialized) || errors.Is(err, os.ErrNotExist) || errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrReadOnlyNoWAL)
		if !retryable || !time.Now().Before(deadline) {
			return nil, err
		}
		timer := time.NewTimer(200 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

// parseNetworkMaps checks a multi-network --db and --rpc-url pair and returns
// them keyed by network. serve and `config check` share it.
func parseNetworkMaps(cfg config.Common) (dbs, rpcURLs map[string]string, err error) {
	dbs, err = config.ParseNetworkMap(cfg.DB)
	if err != nil {
		return nil, nil, clierr.Newf("bad_request", "--db: %v", err)
	}
	if len(dbs) < 2 {
		return nil, nil, clierr.Newf("bad_request", "multi-network serve needs at least two --db entries")
	}
	if !config.IsNetworkMap(cfg.RPCURL) {
		return nil, nil, clierr.Newf("bad_request", "multi-network serve needs --rpc-url mainnet=<url>,testnet=<url>")
	}
	rpcURLs, err = config.ParseNetworkMap(cfg.RPCURL)
	if err != nil {
		return nil, nil, clierr.Newf("bad_request", "--rpc-url: %v", err)
	}
	if len(rpcURLs) != len(dbs) {
		return nil, nil, clierr.Newf("bad_request", "--db and --rpc-url must name the same networks")
	}
	return dbs, rpcURLs, nil
}

// multiNetworkHandler opens one read-only store and RPC client per network.
// The caller keeps it alive until the server returns; stores opened before a
// later error are closed here.
func multiNetworkHandler(ctx context.Context, cfg config.Common, rate int, corsAllowedOrigins []string, obs observability) (http.Handler, func(), error) {
	dbs, rpcURLs, err := parseNetworkMaps(cfg)
	if err != nil {
		return nil, nil, err
	}
	backends := make(map[string]api.Backend, len(dbs))
	var opened []*store.Store
	cleanup := func() {
		for _, s := range opened {
			_ = s.Close()
		}
	}
	for name, db := range dbs {
		url, ok := rpcURLs[name]
		if !ok {
			cleanup()
			return nil, nil, clierr.Newf("bad_request", "--rpc-url is missing %s", name)
		}
		n, err := config.NetworkByName(name)
		if err != nil {
			cleanup()
			return nil, nil, err
		}
		s, err := store.Open(ctx, db, store.Options{Passphrase: n.Passphrase, ReadOnly: true, Pragmas: obs.pragmas})
		if err != nil {
			cleanup()
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		opened = append(opened, s)
		client, err := rpc.New(rpc.Config{URL: url, Timeout: cfg.RPCTimeout, Concurrency: cfg.Concurrency, AuthHeaderName: cfg.RPCHeaderName, AuthHeaderValue: cfg.RPCHeaderValue})
		if err != nil {
			cleanup()
			return nil, nil, fmt.Errorf("%s: %w", name, err)
		}
		network, err := client.GetNetwork(ctx)
		if err != nil {
			cleanup()
			return nil, nil, fmt.Errorf("%s: getNetwork: %w", name, err)
		}
		if network.Passphrase != n.Passphrase {
			cleanup()
			return nil, nil, clierr.Newf("network_mismatch", "%s: RPC serves %q", name, network.Passphrase)
		}
		backends[name] = api.Backend{Store: s, Network: name, RPC: client}
	}
	h, err := api.New(api.Options{Networks: backends, RateLimit: rate, NetworkRateLimits: obs.networkRateLimits, MaxStreams: obs.maxStreams, MaxStreamsPerIP: obs.maxStreamsPerIP, CORSAllowedOrigins: corsAllowedOrigins, Metrics: obs.metrics, CacheMaxAge: obs.cacheMaxAge, Logger: obs.logger})
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return h, cleanup, nil
}

// serveFlags are the flags only serve takes. They are registered in one place
// so `config check` accepts exactly the keys serve does.
type serveFlags struct {
	addr                                                      *string
	rate                                                      *int
	networkRates                                              *string
	maxStreams, maxStreamsPerIP                               *int
	corsOrigins                                               *string
	metrics                                                   *bool
	readHeaderTimeout, readTimeout, writeTimeout, idleTimeout *time.Duration
	maxHeaderBytes                                            *int
	waitForDB, cacheMaxAge                                    *time.Duration
}

func registerServeFlags(fs *flag.FlagSet) serveFlags {
	return serveFlags{
		addr:              fs.String("addr", ":8080", "HTTP listen address"),
		rate:              fs.Int("rate-limit", 0, "requests per minute per peer IP; 0 disables limiting"),
		networkRates:      fs.String("network-rate-limit", "", "per-network override of --rate-limit, e.g. mainnet=60,testnet=600; a served network not named uses --rate-limit"),
		maxStreams:        fs.Int("max-streams", 1000, "open upgrade streams (GET /v1/events/upgrades) in the whole process; over it a request gets 429; 0 disables the cap (env SEP47IDX_MAX_STREAMS)"),
		maxStreamsPerIP:   fs.Int("max-streams-per-ip", 20, "open upgrade streams per peer IP; over it a request gets 429; 0 disables the cap (env SEP47IDX_MAX_STREAMS_PER_IP)"),
		corsOrigins:       fs.String("cors-allowed-origins", "", "comma-separated allowed browser origins; empty allows all (env SEP47IDX_CORS_ALLOWED_ORIGINS)"),
		metrics:           fs.Bool("metrics", false, "serve Prometheus-text request counts and latency histograms at /metrics"),
		readHeaderTimeout: fs.Duration("read-header-timeout", 5*time.Second, "maximum time to read request headers"),
		readTimeout:       fs.Duration("read-timeout", 20*time.Second, "maximum time to read request body"),
		writeTimeout:      fs.Duration("write-timeout", 20*time.Second, "maximum time to write response"),
		idleTimeout:       fs.Duration("idle-timeout", 60*time.Second, "maximum time to wait for next request on keep-alive connection"),
		maxHeaderBytes:    fs.Int("max-header-bytes", 16<<10, "maximum size of request headers in bytes"),
		waitForDB:         fs.Duration("wait-for-db", 0, "duration to wait for the database to be initialized by sync"),
		cacheMaxAge:       fs.Duration("cache-max-age", api.DefaultCacheMaxAge, "max-age of Cache-Control on index reads; keep it at or above the sync --interval; 0 sends no-cache so caches always revalidate"),
	}
}

// validate checks the serve-only values and returns the parsed CORS origins
// and the per-network rate limits (nil when --network-rate-limit is unset).
func (f serveFlags) validate() ([]string, map[string]int, error) {
	limits, err := config.ParseNetworkRateLimits(*f.networkRates)
	if err != nil {
		return nil, nil, clierr.Newf("bad_request", "--network-rate-limit: %v", err)
	}
	allowedOrigins, err := parseCORSAllowedOrigins(*f.corsOrigins)
	if err != nil {
		return nil, nil, err
	}
	if *f.readHeaderTimeout < 0 || *f.readTimeout < 0 || *f.writeTimeout < 0 || *f.idleTimeout < 0 {
		return nil, nil, clierr.Newf("bad_request", "timeouts must not be negative")
	}
	if *f.maxHeaderBytes < 0 {
		return nil, nil, clierr.Newf("bad_request", "max-header-bytes must not be negative")
	}
	if *f.waitForDB < 0 {
		return nil, nil, clierr.Newf("bad_request", "wait-for-db must not be negative")
	}
	if *f.cacheMaxAge < 0 {
		return nil, nil, clierr.Newf("bad_request", "cache-max-age must not be negative")
	}
	if *f.rate < 0 {
		return nil, nil, clierr.Newf("bad_request", "rate-limit must not be negative")
	}
	if *f.maxStreams < 0 || *f.maxStreamsPerIP < 0 {
		return nil, nil, clierr.Newf("bad_request", "max-streams and max-streams-per-ip must not be negative")
	}
	return allowedOrigins, limits, nil
}

// apiCacheMaxAge maps the flag onto api.Options.CacheMaxAge, where zero means
// "the default" and a negative value means "revalidate".
func (f serveFlags) apiCacheMaxAge() time.Duration {
	if *f.cacheMaxAge == 0 {
		return -1
	}
	return *f.cacheMaxAge
}

func parseCORSAllowedOrigins(value string) ([]string, error) {
	if value == "" {
		return nil, nil
	}
	parts := strings.Split(value, ",")
	origins := make([]string, 0, len(parts))
	for _, part := range parts {
		origin := strings.TrimSpace(part)
		if origin == "" {
			return nil, clierr.Newf("bad_request", "--cors-allowed-origins must not contain an empty origin")
		}
		origins = append(origins, origin)
	}
	return origins, nil
}

func serveHTTP(ctx context.Context, listener net.Listener, handler http.Handler, readHeaderTimeout, readTimeout, writeTimeout, idleTimeout time.Duration, maxHeaderBytes int) error {
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
	}
	// A stream never returns by itself, so Shutdown would wait for the full
	// timeout; tell the handler to end its streams first.
	if c, ok := handler.(interface{ CloseStreams() }); ok {
		server.RegisterOnShutdown(c.CloseStreams)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
			return err
		}
		err := <-done
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
