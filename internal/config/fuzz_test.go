package config

import (
	"errors"
	"flag"
	"io"
	"net/url"
	"strings"
	"testing"

	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
)

// configFileCorpus holds the config files the unit tests use, plus every
// limit at and past its bounds, so mutations start next to each edge.
var configFileCorpus = []string{
	`{"network":"mainnet","rpc-url":"https://file"}`,
	`{"network":"mainnet"}`,
	`{"rpc-timeout":"30s","rpc-concurrency":8,"json":true}`,
	`{"config":"self.json","db":"./data/x.db"}`,
	`{"unknown-key":1}`,
	`{"rpc-url":"https://user:pw@host"}`,
	`{"rpc-url":"mainnet=https://a.example,testnet=https://b.example","db":"mainnet=./m.db,testnet=./t.db"}`,
	`{"rpc-url":"mainnet=https://u:p@a.example,testnet=https://b.example"}`,
	`{"rpc-header-name":"Authorization"}`,
	`{"max-wasm-bytes":"4MiB","max-section-bytes":"256KiB","max-sections":10000,"max-xdr-depth":500}`,
	`{"max-wasm-bytes":"64MiB","max-xdr-depth":1500,"max-xdr-base64-bytes":"256MiB"}`,
	`{"max-wasm-bytes":"65MiB"}`,
	`{"max-xdr-depth":1501}`,
	`{"max-xdr-base64-bytes":"257MiB"}`,
	`{"max-sections":0}`,
	`{"max-section-bytes":"2MiB","max-wasm-bytes":"1MiB"}`,
	`{"rate-limit":-1}`,
	`{"rate-limit":600}`,
	`null`,
	`[]`,
	`{}`,
}

// newFuzzFlagSet registers the flags serve and sync accept, so every key a
// real config file may set is reachable by mutation.
func newFuzzFlagSet() (*flag.FlagSet, func() (Common, error), func() (Limits, error)) {
	fs := flag.NewFlagSet("fuzz", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	common := RegisterCommon(fs)
	limits := RegisterLimits(fs)
	// serve's own flag; serve rejects a negative value after resolving.
	fs.Int("rate-limit", 0, "")
	return fs, common, limits
}

// FuzzApplyFile mutates operator config files. For every file that is
// accepted, the resolved configuration must pass validation and keep every
// limit inside its documented bound: a parser that accepted an out-of-range
// limit would quietly disable the protection the limit provides.
func FuzzApplyFile(f *testing.F) {
	for _, s := range configFileCorpus {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		fs, resolveCommon, resolveLimits := newFuzzFlagSet()
		if err := fs.Parse(nil); err != nil {
			t.Fatal(err)
		}
		if err := applyFileBytes(fs, "fuzz.json", data); err != nil {
			if len(data) > MaxConfigFileBytes && !errors.Is(err, ErrConfigFileTooLarge) {
				t.Fatalf("%d-byte file: err = %v, want ErrConfigFileTooLarge", len(data), err)
			}
			return
		}
		if len(data) > MaxConfigFileBytes {
			t.Fatalf("accepted a %d-byte file", len(data))
		}
		// --config is unset, so the resolvers apply only env (empty in the
		// fuzz environment) on top of what the file set.
		if c, err := resolveCommon(); err == nil {
			checkCommon(t, c)
		}
		if l, err := resolveLimits(); err == nil {
			checkLimits(t, l)
		}
	})
}

func checkCommon(t *testing.T, c Common) {
	t.Helper()
	if _, err := NetworkByName(c.Network.Name); err != nil {
		t.Fatalf("accepted unknown network %q", c.Network.Name)
	}
	if c.RPCTimeout <= 0 || c.Concurrency <= 0 {
		t.Fatalf("accepted rpc-timeout=%v rpc-concurrency=%d", c.RPCTimeout, c.Concurrency)
	}
	if (c.RPCHeaderName == "") != (c.RPCHeaderValue == "") {
		t.Fatal("accepted a header name without a value, or a value without a name")
	}
	if c.DB == "" {
		t.Fatal("accepted an empty db path")
	}
	// An empty rpc-url is allowed here (mainnet has no default); commands
	// that dial RPC refuse it with RequireRPC.
	// A value is one URL, a failover list of them (#394) or a network map;
	// each URL that would be dialed must parse and carry no credentials.
	// The split and the map test are the ones ValidateRPCURLs uses.
	urls := SplitRPCURLs(c.RPCURL)
	if rpcValueIsNetworkMap(c.RPCURL) {
		m, err := ParseNetworkMap(c.RPCURL)
		if err != nil {
			t.Fatalf("accepted unparseable rpc-url map %q: %v", c.RPCURL, err)
		}
		urls = urls[:0]
		for _, v := range m {
			urls = append(urls, v)
		}
	}
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("accepted unparseable rpc-url %q", raw)
		}
		if u.User != nil {
			t.Fatalf("accepted rpc-url with credentials %q", raw)
		}
	}
}

func checkLimits(t *testing.T, l Limits) {
	t.Helper()
	if err := l.Validate(); err != nil {
		t.Fatalf("resolved limits fail Validate: %v", err)
	}
	switch {
	case l.MaxWasmBytes < 1 || l.MaxWasmBytes > sepmeta.MaxConfigurableWasmBytes:
		t.Fatalf("max-wasm-bytes %d out of [1, %d]", l.MaxWasmBytes, sepmeta.MaxConfigurableWasmBytes)
	case l.MaxSectionBytes < 1 || l.MaxSectionBytes > l.MaxWasmBytes:
		t.Fatalf("max-section-bytes %d out of [1, max-wasm-bytes %d]", l.MaxSectionBytes, l.MaxWasmBytes)
	case l.MaxSections < 1 || l.MaxSections > l.MaxWasmBytes/2:
		t.Fatalf("max-sections %d out of [1, %d]", l.MaxSections, l.MaxWasmBytes/2)
	case l.MaxXDRDepth < 1 || l.MaxXDRDepth > sepmeta.MaxConfigurableXDRDepth:
		t.Fatalf("max-xdr-depth %d out of [1, %d]", l.MaxXDRDepth, sepmeta.MaxConfigurableXDRDepth)
	case l.MaxXDRBase64Bytes < 1 || l.MaxXDRBase64Bytes > MaxConfigurableXDRBase64Bytes:
		t.Fatalf("max-xdr-base64-bytes %d out of [1, %d]", l.MaxXDRBase64Bytes, MaxConfigurableXDRBase64Bytes)
	}
	// The recorded form must round-trip, because sync_state stores it.
	js, err := l.JSON()
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseLimitsJSON(js)
	if err != nil || back != l {
		t.Fatalf("limits JSON round trip: %+v, %v; want %+v", back, err, l)
	}
}

// FuzzParseNetworkMap mutates multi-network --db and --rpc-url values. Every
// accepted map must name only known networks, each once, with a non-empty,
// trimmed, comma-free value, and must re-parse to itself.
func FuzzParseNetworkMap(f *testing.F) {
	for _, s := range []string{
		"mainnet=./data/mainnet.db, testnet=./data/testnet.db",
		"mainnet=https://a.example,testnet=https://b.example,futurenet=https://c.example",
		"", "mainnet", "mainnet=", "devnet=./x.db", "mainnet=a,mainnet=b", "mainnet=a,,",
		"mainnet==a", " mainnet = a ",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		m, err := ParseNetworkMap(in)
		if err != nil {
			return
		}
		if len(m) == 0 {
			t.Fatal("accepted an empty map")
		}
		parts := make([]string, 0, len(m))
		for _, name := range sortedKeys(m) {
			if _, err := NetworkByName(name); err != nil {
				t.Fatalf("accepted unknown network %q", name)
			}
			v := m[name]
			if v == "" || v != strings.TrimSpace(v) || strings.Contains(v, ",") {
				t.Fatalf("network %s: accepted value %q", name, v)
			}
			parts = append(parts, name+"="+v)
		}
		again, err := ParseNetworkMap(strings.Join(parts, ","))
		if err != nil || len(again) != len(m) {
			t.Fatalf("re-parse of %v: %v, %v", m, again, err)
		}
		for k, v := range m {
			if again[k] != v {
				t.Fatalf("re-parse changed %s: %q -> %q", k, v, again[k])
			}
		}
	})
}

func TestValidateRPCURLs(t *testing.T) {
	ok := []string{"", "https://rpc.example", "mainnet=https://a.example,testnet=https://b.example"}
	for _, v := range ok {
		if err := ValidateRPCURLs(v, false); err != nil {
			t.Errorf("%q: %v", v, err)
		}
	}
	for _, v := range []string{
		"https://u:p@rpc.example",
		"mainnet=https://u:p@a.example,testnet=https://b.example",
		"testnet=https://b.example,mainnet=https://u@a.example",
	} {
		if err := ValidateRPCURLs(v, false); !errors.Is(err, ErrCredentialsInURL) {
			t.Errorf("%q: err = %v, want ErrCredentialsInURL", v, err)
		}
	}
	if err := ValidateRPCURLs("devnet=https://x", false); err == nil {
		t.Error("unknown network accepted")
	}
}

func TestRegisterCommonAcceptsMultiNetworkRPCURL(t *testing.T) {
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	resolve := RegisterCommon(fs)
	if err := fs.Parse([]string{"--rpc-url", "mainnet=https://a.example,testnet=https://b.example"}); err != nil {
		t.Fatal(err)
	}
	if _, err := resolve(); err != nil {
		t.Fatalf("multi-network rpc-url rejected: %v", err)
	}
}

func TestApplyFileRejectsOversizeAndNonObject(t *testing.T) {
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	fs.String("db", "", "")
	big := `{"db":"` + strings.Repeat("a", MaxConfigFileBytes) + `"}`
	if err := ApplyFile(fs, writeConfig(t, big)); !errors.Is(err, ErrConfigFileTooLarge) {
		t.Fatalf("oversize: err = %v, want ErrConfigFileTooLarge", err)
	}
	for _, s := range []string{"null", "[]", `{"db":"a"} trailing`} {
		if err := ApplyFile(fs, writeConfig(t, s)); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}
