package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/Soroban-CII/soroindex/internal/api"
	"github.com/Soroban-CII/soroindex/internal/clierr"
	"github.com/Soroban-CII/soroindex/internal/config"
)

func init() {
	commands["config"] = command{
		summary:   "validate a config file without running (config check FILE)",
		run:       runConfig,
		files:     true,
		argValues: func() []string { return []string{"check"} },
	}
}

// redacted replaces every secret in output.
const redacted = "[redacted]"

// urlCredentials matches the userinfo of a URL, wherever it appears in a
// string, so it is hidden in settings and in error messages alike.
var urlCredentials = regexp.MustCompile(`(://)[^/@\s,]*@`)

// redactURLs hides URL credentials in s.
func redactURLs(s string) string {
	return urlCredentials.ReplaceAllString(s, "${1}"+redacted+"@")
}

// effectiveConfig is what `config check` prints: the settings a command
// would start with. Secrets never appear in it.
type effectiveConfig struct {
	File     string         `json:"file"`
	For      string         `json:"for"`
	Networks []networkConf  `json:"networks"`
	RPC      rpcConf        `json:"rpc"`
	Limits   *config.Limits `json:"limits,omitempty"`
	SQLite   sqliteConf     `json:"sqlite"`
	Serve    *serveConf     `json:"serve,omitempty"`
	Sync     *syncConf      `json:"sync,omitempty"`
}

// sqliteConf is the effective --sqlite-* tuning (#394), defaults filled in.
type sqliteConf struct {
	CacheKiB          int    `json:"cache_kib"`
	MmapMiB           int    `json:"mmap_mib"`
	BusyTimeout       string `json:"busy_timeout"`
	WALAutocheckpoint int    `json:"wal_autocheckpoint"`
}

type networkConf struct {
	Name   string `json:"name"`
	DB     string `json:"db"`
	RPCURL string `json:"rpc_url"`
}

type rpcConf struct {
	Timeout     string `json:"timeout"`
	Concurrency int    `json:"concurrency"`
	HeaderName  string `json:"header_name,omitempty"`
	HeaderValue string `json:"header_value,omitempty"`
}

type serveConf struct {
	Addr              string         `json:"addr"`
	RateLimit         int            `json:"rate_limit"`
	NetworkRateLimits map[string]int `json:"network_rate_limits,omitempty"`
	MaxStreams        int            `json:"max_streams"`
	MaxStreamsPerIP   int            `json:"max_streams_per_ip"`
	CORSOrigins       []string       `json:"cors_allowed_origins"`
	Metrics           bool           `json:"metrics"`
	ReadHeaderTimeout string         `json:"read_header_timeout"`
	ReadTimeout       string         `json:"read_timeout"`
	WriteTimeout      string         `json:"write_timeout"`
	IdleTimeout       string         `json:"idle_timeout"`
	MaxHeaderBytes    int            `json:"max_header_bytes"`
	WaitForDB         string         `json:"wait_for_db"`
	CacheMaxAge       string         `json:"cache_max_age"`
}

type syncConf struct {
	Follow      bool   `json:"follow"`
	Interval    string `json:"interval"`
	StartLedger uint64 `json:"start_ledger"`
	StopLedger  uint64 `json:"stop_ledger"`
	UntilLedger uint64 `json:"until_ledger"`
	Seed        string `json:"seed,omitempty"`
	VerifyURL   string `json:"verify_url,omitempty"`
}

// configUsage heads `config -h`; the flags follow it.
const configUsage = `Usage of config:
  sep47idx config check [--for serve|sync] [--json] FILE
    	validate FILE as serve or sync would and print the effective settings
`

// runConfig implements `sep47idx config check [--for serve|sync] [--json]
// FILE`: it parses and validates a config file exactly as the chosen command
// does at startup (same flags, same resolvers), then prints the effective
// settings. It opens no database and makes no network request. check is the
// only subcommand. Its flags are one flag set built with newFlagSet, like
// every command's, so -h, completion and docs/cli.md see them, and every
// failure goes through fail so --json is honoured.
func runConfig(args []string, stdout, stderr io.Writer) int {
	jsonMode := jsonRequested(args)
	fs := newFlagSet("config", stderr, jsonMode)
	target := fs.String("for", "serve", "command whose flags the file is checked against: serve or sync")
	fs.Bool("json", false, "print JSON")
	fs.Usage = func() {
		_, _ = io.WriteString(fs.Output(), configUsage) // usage output is best effort, as flag's own is
		fs.PrintDefaults()
	}
	var sub, file string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		file, args = args[0], args[1:]
	}
	if err := parse(fs, args); err != nil {
		return readExit("config", err, stderr, jsonMode)
	}
	if sub != "check" {
		return fail(stderr, jsonMode, "config", clierr.Newf("bad_request", "usage: sep47idx config check [--for serve|sync] [--json] FILE"))
	}
	if file == "" && fs.NArg() == 1 {
		file = fs.Arg(0)
	} else if fs.NArg() != 0 || file == "" {
		return fail(stderr, jsonMode, "config check", clierr.Newf("bad_request", "exactly one config FILE is required"))
	}
	eff, err := checkConfig(file, *target)
	if err != nil {
		return fail(stderr, jsonMode, "config check", clierr.Newf("bad_request", "%s", redactURLs(err.Error())))
	}
	if jsonMode {
		if err := jsonOutput(stdout, eff); err != nil {
			return exitError
		}
		return exitOK
	}
	if _, err := io.WriteString(stdout, eff.text()); err != nil {
		return exitError
	}
	return exitOK
}

// checkConfig applies the file to the flag set of the named command and runs
// that command's resolvers and validators. Like startup, it also applies any
// SEP47IDX_* variables in the current environment, which override the file.
func checkConfig(path, target string) (effectiveConfig, error) {
	fs := flag.NewFlagSet("config", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	resolve := config.RegisterCommon(fs)
	eff := effectiveConfig{File: path, For: target}
	var limits func() (config.Limits, error)
	// serve and sync both take the --sqlite-* flags (#394), so a file may
	// set them for either.
	pragmas := registerPragmaFlags(fs)
	var sv serveFlags
	var sy syncFlags
	switch target {
	case "serve":
		sv = registerServeFlags(fs)
	case "sync":
		limits = config.RegisterLimits(fs)
		sy = registerSyncFlags(fs)
	default:
		return eff, fmt.Errorf("--for must be serve or sync, not %q", target)
	}
	if err := fs.Parse([]string{"--config", path}); err != nil {
		return eff, err
	}
	cfg, err := resolve()
	if err != nil {
		return eff, err
	}
	// Checked as store.Open checks them, before anything is opened.
	p := pragmas()
	if err := p.Validate(); err != nil {
		return eff, err
	}
	p = p.WithDefaults()
	eff.SQLite = sqliteConf{CacheKiB: p.CacheSizeKiB, MmapMiB: p.MmapSizeMiB, BusyTimeout: p.BusyTimeout.String(), WALAutocheckpoint: p.WALAutocheckpoint}
	eff.RPC = rpcConf{Timeout: cfg.RPCTimeout.String(), Concurrency: cfg.Concurrency, HeaderName: cfg.RPCHeaderName}
	if cfg.RPCHeaderValue != "" {
		eff.RPC.HeaderValue = redacted
	}
	eff.Networks = []networkConf{{Name: cfg.Network.Name, DB: cfg.DB, RPCURL: cfg.RPCURL}}
	switch target {
	case "serve":
		origins, networkLimits, err := sv.validate()
		if err != nil {
			return eff, err
		}
		for _, origin := range origins {
			if err := api.ValidateCORSOrigin(origin); err != nil {
				return eff, err
			}
		}
		if config.IsNetworkMap(cfg.DB) {
			if wasSet(fs, "network") {
				return eff, errors.New("--network cannot be combined with a multi-network --db")
			}
			if eff.Networks, err = multiNetworks(cfg); err != nil {
				return eff, err
			}
		} else if err := singleRPC(cfg); err != nil {
			return eff, err
		}
		eff.Serve = &serveConf{
			Addr: *sv.addr, RateLimit: *sv.rate, NetworkRateLimits: networkLimits, MaxStreams: *sv.maxStreams, MaxStreamsPerIP: *sv.maxStreamsPerIP, CORSOrigins: origins, Metrics: *sv.metrics,
			ReadHeaderTimeout: sv.readHeaderTimeout.String(), ReadTimeout: sv.readTimeout.String(),
			WriteTimeout: sv.writeTimeout.String(), IdleTimeout: sv.idleTimeout.String(),
			MaxHeaderBytes: *sv.maxHeaderBytes, WaitForDB: sv.waitForDB.String(), CacheMaxAge: sv.cacheMaxAge.String(),
		}
	case "sync":
		l, err := limits()
		if err != nil {
			return eff, err
		}
		if err := sy.validate(fs); err != nil {
			return eff, err
		}
		if *sy.seed != "" || sy.incremental() {
			if err := singleRPC(cfg); err != nil {
				return eff, err
			}
		}
		eff.Limits = &l
		eff.Sync = &syncConf{Follow: *sy.follow, Interval: sy.interval.String(), StartLedger: *sy.start, StopLedger: *sy.stop, UntilLedger: *sy.until, Seed: *sy.seed, VerifyURL: *sy.verifyURL}
	}
	for i := range eff.Networks {
		eff.Networks[i].RPCURL = redactURLs(eff.Networks[i].RPCURL)
	}
	eff.Sync = redactSync(eff.Sync)
	return eff, nil
}

func redactSync(s *syncConf) *syncConf {
	if s != nil {
		s.VerifyURL = redactURLs(s.VerifyURL)
	}
	return s
}

// singleRPC requires one RPC URL: a network=url map only works with a
// multi-network serve.
func singleRPC(cfg config.Common) error {
	if _, err := config.ParseNetworkMap(cfg.RPCURL); err == nil {
		return errors.New("--rpc-url network=url maps need a multi-network serve --db")
	}
	return cfg.RequireRPC()
}

// multiNetworks validates a multi-network --db/--rpc-url pair the way serve
// does and lists the networks in name order.
func multiNetworks(cfg config.Common) ([]networkConf, error) {
	dbs, rpcURLs, err := parseNetworkMaps(cfg)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(dbs))
	for n := range dbs {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]networkConf, 0, len(names))
	for _, n := range names {
		out = append(out, networkConf{Name: n, DB: dbs[n], RPCURL: rpcURLs[n]})
	}
	return out, nil
}

// text renders the human form: one setting per line, secrets already redacted.
func (e effectiveConfig) text() string {
	var b strings.Builder
	line := func(k string, v any) { fmt.Fprintf(&b, "%-24s %v\n", k, v) }
	fmt.Fprintf(&b, "%s: OK (checked for %s)\n", e.File, e.For)
	for _, n := range e.Networks {
		line("network", n.Name)
		line("  db", n.DB)
		line("  rpc-url", n.RPCURL)
	}
	line("rpc-timeout", e.RPC.Timeout)
	line("rpc-concurrency", e.RPC.Concurrency)
	if e.RPC.HeaderName != "" {
		line("rpc-header-name", e.RPC.HeaderName)
		line("rpc-header-value", e.RPC.HeaderValue)
	}
	if l := e.Limits; l != nil {
		line("limits", l.String())
	}
	line("sqlite-cache-kib", e.SQLite.CacheKiB)
	line("sqlite-mmap-mib", e.SQLite.MmapMiB)
	line("sqlite-busy-timeout", e.SQLite.BusyTimeout)
	line("sqlite-wal-autocheckpoint", e.SQLite.WALAutocheckpoint)
	if s := e.Serve; s != nil {
		line("addr", s.Addr)
		line("rate-limit", s.RateLimit)
		if len(s.NetworkRateLimits) > 0 {
			names := make([]string, 0, len(s.NetworkRateLimits))
			for name := range s.NetworkRateLimits {
				names = append(names, name)
			}
			sort.Strings(names)
			for i, name := range names {
				names[i] = name + "=" + strconv.Itoa(s.NetworkRateLimits[name])
			}
			line("network-rate-limit", strings.Join(names, ","))
		}
		line("max-streams", s.MaxStreams)
		line("max-streams-per-ip", s.MaxStreamsPerIP)
		line("cors-allowed-origins", strings.Join(s.CORSOrigins, ","))
		line("metrics", s.Metrics)
		line("cache-max-age", s.CacheMaxAge)
		line("read-header-timeout", s.ReadHeaderTimeout)
		line("read-timeout", s.ReadTimeout)
		line("write-timeout", s.WriteTimeout)
		line("idle-timeout", s.IdleTimeout)
		line("max-header-bytes", s.MaxHeaderBytes)
		line("wait-for-db", s.WaitForDB)
	}
	if s := e.Sync; s != nil {
		line("follow", s.Follow)
		line("interval", s.Interval)
		line("start-ledger", s.StartLedger)
		line("stop-ledger", s.StopLedger)
		line("until-ledger", s.UntilLedger)
		if s.Seed != "" {
			line("seed", s.Seed)
		}
		if s.VerifyURL != "" {
			line("verify-url", s.VerifyURL)
		}
	}
	return b.String()
}
