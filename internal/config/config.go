// Package config resolves command settings from flags and SEP47IDX_*
// environment variables in one place. A flag given on the command line
// always overrides the environment; the environment overrides defaults.
package config

import (
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
)

// EnvPrefix prefixes every environment variable: --rpc-url is
// SEP47IDX_RPC_URL.
const EnvPrefix = "SEP47IDX_"

// Network identifies a Stellar network by its passphrase, which is what the
// RPC node reports and what the database records.
type Network struct {
	Name       string
	Passphrase string
	// DefaultRPCURL is empty when no public endpoint is assumed; the
	// operator must then pass --rpc-url.
	DefaultRPCURL string
}

// Known networks. SDF runs a public testnet and futurenet RPC but no
// public mainnet RPC, so mainnet has no default URL.
// Passphrases from developers.stellar.org/docs/networks, checked 2026-10-24.
var (
	Mainnet   = Network{Name: "mainnet", Passphrase: "Public Global Stellar Network ; September 2015"}
	Testnet   = Network{Name: "testnet", Passphrase: "Test SDF Network ; September 2015", DefaultRPCURL: "https://soroban-testnet.stellar.org"}
	Futurenet = Network{Name: "futurenet", Passphrase: "Test SDF Future Network ; October 2022", DefaultRPCURL: "https://rpc-futurenet.stellar.org"} // #nosec G101 -- a network passphrase is public, not a credential
)

// ErrUnknownNetwork means --network named no known network.
var ErrUnknownNetwork = errors.New("unknown network")

// networks is every network --network accepts, in the order help text and
// shell completion list them.
var networks = []Network{Mainnet, Testnet, Futurenet}

// NetworkNames returns the names --network accepts. Shell completion offers
// this list, so it cannot suggest a name NetworkByName would refuse.
func NetworkNames() []string {
	names := make([]string, len(networks))
	for i, n := range networks {
		names[i] = n.Name
	}
	return names
}

// NetworkByName returns the network called name ("mainnet", "testnet", or "futurenet").
func NetworkByName(name string) (Network, error) {
	for _, n := range networks {
		if n.Name == name {
			return n, nil
		}
	}
	return Network{}, fmt.Errorf("%w %q (want mainnet, testnet, or futurenet)", ErrUnknownNetwork, name)
}

// ErrInvalidValue marks a flag, environment variable or config-file value
// that is missing, malformed or out of range. The CLI error catalog maps it to
// bad_request, so a JSON consumer sees bad input as bad input rather than as
// an internal failure. Marking an error with it does not change its message.
var ErrInvalidValue = errors.New("invalid value")

// invalidValue carries ErrInvalidValue alongside the original error, keeping
// the original's message and leaving it reachable through errors.Is/As.
type invalidValue struct{ err error }

func (e invalidValue) Error() string   { return e.err.Error() }
func (e invalidValue) Unwrap() []error { return []error{e.err, ErrInvalidValue} }

// invalid marks err as ErrInvalidValue.
func invalid(err error) error { return invalidValue{err: err} }

// ErrCredentialsInURL is returned when the RPC URL contains a username or
// password. Credentials in URLs end up in logs; use --rpc-header-name /
// --rpc-header-value instead.
var ErrCredentialsInURL = errors.New("RPC URL must not contain credentials; use --rpc-header-name and --rpc-header-value instead")

// Common holds the flags every command shares (CLAUDE.md §5.12).
type Common struct {
Network           Network
	RPCURL            string
	DB                string
	JSON              bool
	RPCTimeout        time.Duration
	Concurrency       int
	RPCHeaderName     string // header name, e.g. "Authorization"; not secret
	AllowInsecureHTTP bool
	RPCHeaderValue    string // header value; never logged or stored
}

// RedactedRPCURL returns the URL with sensitive userinfo and query parameters removed.
func (c Common) RedactedRPCURL() string {
	// Each failover provider (#394) is redacted on its own, so the second
	// URL's userinfo or query is masked as the first one's is.
	urls := c.RPCURLs()
	for i, u := range urls {
		urls[i] = RedactURL(u)
	}
	return strings.Join(urls, ",")
}

// urlList implements flag.Value.
type urlList []string

func (l *urlList) String() string     { return strings.Join(*l, ",") }
func (l *urlList) Set(s string) error { *l = append(*l, strings.Split(s, ",")...); return nil }

// commonRaw holds flag values before resolution.
type commonRaw struct {
	network, db                   string
	rpcURL                        urlList
	json                          bool
	rpcTimeout                    time.Duration
	concurrency                   int
	rpcHeaderName, rpcHeaderValue string
	AllowInsecureHTTP             bool
}

// RegisterCommon adds the shared flags to fs and returns a function that
// resolves them after fs.Parse, applying a config file and environment
// variables to any flag not set on the command line.
//
// Precedence (highest to lowest): command-line flag > env var > config file > default.
// Secrets are never read from the config file; see ApplyFile.
func RegisterCommon(fs *flag.FlagSet) func() (Common, error) {
	var r commonRaw
	var configFile string
	fs.StringVar(&configFile, "config", "", "path to a JSON config file (env SEP47IDX_CONFIG); flags > env > file > defaults; secrets are not accepted from the file")
	fs.StringVar(&r.network, "network", "testnet", "network: mainnet, testnet, or futurenet (env SEP47IDX_NETWORK)")
	fs.Var(&r.rpcURL, "rpc-url", "Stellar RPC URL; repeat the flag or comma-separate URLs (env SEP47IDX_RPC_URL) to add failover providers, tried in the order given (testnet default "+Testnet.DefaultRPCURL+", futurenet default "+Futurenet.DefaultRPCURL+")")
	fs.StringVar(&r.db, "db", "", "SQLite database path (env SEP47IDX_DB; default ./data/<network>.db)")
	fs.BoolVar(&r.json, "json", false, "print JSON (env SEP47IDX_JSON)")
	fs.DurationVar(&r.rpcTimeout, "rpc-timeout", 30*time.Second, "timeout per RPC attempt (env SEP47IDX_RPC_TIMEOUT)")
	fs.IntVar(&r.concurrency, "rpc-concurrency", 4, "RPC requests in flight (env SEP47IDX_RPC_CONCURRENCY)")
	fs.StringVar(&r.rpcHeaderName, "rpc-header-name", "", "HTTP header name to send on every RPC request, e.g. Authorization (env SEP47IDX_RPC_HEADER_NAME)")
	fs.BoolVar(&r.AllowInsecureHTTP, "allow-insecure-http", false, "allow plain http:// RPC URLs for non-loopback hosts (env SEP47IDX_ALLOW_INSECURE_HTTP)")
	fs.StringVar(&r.rpcHeaderValue, "rpc-header-value", "", "value for --rpc-header-name; never logged or stored (env SEP47IDX_RPC_HEADER_VALUE)")
	return func() (Common, error) {
		// Apply env vars first (flags > env > file > defaults): once env
		// fills any unset flags, ApplyFile only touches what is still at its
		// default. The config flag itself may be set by SEP47IDX_CONFIG here.
		if err := ApplyEnv(fs, os.LookupEnv); err != nil {
			return Common{}, err
		}
		// configFile now reflects the CLI or env value.
		if err := ApplyFile(fs, configFile); err != nil {
			return Common{}, err
		}
		n, err := NetworkByName(r.network)
		if err != nil {
			return Common{}, err
		}
		c := Common{
			Network: n, RPCURL: r.rpcURL.String(), DB: r.db, JSON: r.json,
			RPCTimeout: r.rpcTimeout, Concurrency: r.concurrency,
			RPCHeaderName: r.rpcHeaderName, RPCHeaderValue: r.rpcHeaderValue, AllowInsecureHTTP: r.AllowInsecureHTTP,
		}
		if c.RPCURL == "" {
			c.RPCURL = n.DefaultRPCURL
		}
		if c.DB == "" {
			c.DB = "./data/" + n.Name + ".db"
		}
		if c.RPCTimeout <= 0 || c.Concurrency <= 0 {
			return Common{}, invalid(errors.New("--rpc-timeout and --rpc-concurrency must be positive"))
		}
		if (c.RPCHeaderName == "") != (c.RPCHeaderValue == "") {
			return Common{}, invalid(errors.New("--rpc-header-name and --rpc-header-value must both be set or both be unset"))
		}
		if err := ValidateRPCURLs(c.RPCURL, c.AllowInsecureHTTP); err != nil {
			return Common{}, err
		}
		// Keep exactly what was validated: the providers trimmed and
		// de-duplicated (#394). Code that reads RPCURL directly then dials
		// the URL that passed the check, not " https://x" with a stray space.
		if !rpcValueIsNetworkMap(c.RPCURL) {
			c.RPCURL = strings.Join(SplitRPCURLs(c.RPCURL), ",")
		}
		return c, nil
	}
}

// RedactURL masks userinfo and query parameters to avoid leaking secrets.
func RedactURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "[invalid URL]"
	}
	if u.User != nil {
		u.User = url.UserPassword("redacted", "redacted")
	}
	if u.RawQuery != "" {
		u.RawQuery = "redacted"
	}
	return u.String()
}

// ValidateRPCURL checks one URL for credentials and insecure protocol usage.
// A multi-network map goes through ValidateRPCURLs, which checks each entry.
func ValidateRPCURL(rawURL string, allowInsecure bool) error {
	if rawURL == "" {
		return nil
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return invalid(fmt.Errorf("invalid RPC URL: %w", err))
	}
	if u.User != nil {
		return ErrCredentialsInURL
	}
	if u.Scheme == "http" {
		host := u.Hostname()
		if host != "localhost" && host != "127.0.0.1" && host != "::1" && !allowInsecure {
			return fmt.Errorf("insecure RPC URL %q: only HTTPS is allowed for non-loopback hosts; pass --allow-insecure-http to override", rawURL)
		}
	}
	return nil
}

// ValidateRPCURLs validates a --rpc-url value that is either one URL or a
// multi-network map (mainnet=<url>,testnet=<url>). A map is checked entry by
// entry: parsing the whole map as one URL always fails, and would skip the
// credential check on each URL that multi-network serve actually dials.
func ValidateRPCURLs(value string, allowInsecure bool) error {
	if !rpcValueIsNetworkMap(value) {
		// One URL, or a failover list of them (#394): each provider is
		// checked on its own, so a credential in a later entry is found.
		for _, u := range SplitRPCURLs(value) {
			if err := ValidateRPCURL(u, allowInsecure); err != nil {
				return err
			}
		}
		return nil
	}
	urls, err := ParseNetworkMap(value)
	if err != nil {
		return invalid(fmt.Errorf("--rpc-url: %w", err))
	}
	for _, name := range sortedKeys(urls) {
		if err := ValidateRPCURL(urls[name], allowInsecure); err != nil {
			return fmt.Errorf("--rpc-url %s: %w", name, err)
		}
	}
	return nil
}

// rpcValueIsNetworkMap is IsNetworkMap for an --rpc-url value. One URL can
// carry "=" in its query (an API key, say), so the value is a map only when
// the text before its first "=" is not the start of a URL. A malformed map
// such as "devnet=https://x" still counts as a map and is rejected, rather
// than being read as one URL whose credentials would go unchecked.
func rpcValueIsNetworkMap(value string) bool {
	i := strings.Index(value, "=")
	return i >= 0 && !strings.Contains(value[:i], "://")
}

// RequireRPC returns an error naming the flag when no RPC URL is known.
func (c Common) RequireRPC() error {
	if c.RPCURL == "" {
		return invalid(fmt.Errorf("no RPC URL for %s: pass --rpc-url or set %sRPC_URL", c.Network.Name, EnvPrefix))
	}
	return nil
}

// EnvName returns the environment variable for a flag: "rpc-url" ->
// "SEP47IDX_RPC_URL".
func EnvName(flagName string) string {
	return EnvPrefix + strings.ToUpper(strings.ReplaceAll(flagName, "-", "_"))
}

// ApplyEnv sets every flag in fs that was not given on the command line
// from its environment variable, if present and non-empty. An empty
// variable is treated as unset, so "SEP47IDX_RPC_URL=" cannot blank a
// default. lookup is os.LookupEnv in
// production and a map in tests.
func ApplyEnv(fs *flag.FlagSet, lookup func(string) (string, bool)) error {
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	var err error
	fs.VisitAll(func(f *flag.Flag) {
		if err != nil || set[f.Name] {
			return
		}
		if v, ok := lookup(EnvName(f.Name)); ok && v != "" {
			if e := fs.Set(f.Name, v); e != nil {
				err = invalid(fmt.Errorf("%s=%q: %w", EnvName(f.Name), v, e))
			}
		}
	})
	return err
}
