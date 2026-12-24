package config

import (
	"errors"
	"flag"
	"reflect"
	"testing"
)

func parseCommon(t *testing.T, env map[string]string, args ...string) (Common, error) {
	t.Helper()
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	resolve := RegisterCommon(fs)
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
	return resolve()
}

func TestRPCURLsRepeatedFlagKeepsOrder(t *testing.T) {
	c, err := parseCommon(t, nil, "--rpc-url", "https://a.example", "--rpc-url", "https://b.example")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := c.RPCURLs(), []string{"https://a.example", "https://b.example"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestRPCURLsCommaSeparatedEnv(t *testing.T) {
	c, err := parseCommon(t, map[string]string{"SEP47IDX_RPC_URL": "https://a.example, https://b.example,,https://a.example"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := c.RPCURLs(), []string{"https://a.example", "https://b.example"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestRPCURLsSingleURLIsUnchanged(t *testing.T) {
	c, err := parseCommon(t, nil, "--rpc-url", "https://only.example")
	if err != nil || c.RPCURL != "https://only.example" || len(c.RPCURLs()) != 1 {
		t.Fatalf("got %q %v, %v", c.RPCURL, c.RPCURLs(), err)
	}
}

func TestRPCURLsFlagBeatsEnv(t *testing.T) {
	c, err := parseCommon(t, map[string]string{"SEP47IDX_RPC_URL": "https://env.example"}, "--rpc-url", "https://flag.example")
	if err != nil || !reflect.DeepEqual(c.RPCURLs(), []string{"https://flag.example"}) {
		t.Fatalf("got %v, %v", c.RPCURLs(), err)
	}
}

func TestRPCURLsEachProviderIsCheckedForCredentials(t *testing.T) {
	_, err := parseCommon(t, nil, "--rpc-url", "https://a.example", "--rpc-url", "https://user:pw@b.example")
	if !errors.Is(err, ErrCredentialsInURL) {
		t.Fatalf("err = %v, want ErrCredentialsInURL", err)
	}
}

func TestRPCURLsNetworkMapIsNotAProviderList(t *testing.T) {
	c, err := parseCommon(t, nil, "--rpc-url", "mainnet=https://m.example,testnet=https://t.example")
	if err != nil || len(c.RPCURLs()) != 1 {
		t.Fatalf("got %v, %v", c.RPCURLs(), err)
	}
}

func TestRedactedRPCURLMasksEveryProvider(t *testing.T) {
	c := Common{RPCURL: "https://a.example/?key=one,https://b.example/rpc?key=two"}
	got := c.RedactedRPCURL()
	if want := "https://a.example/?redacted,https://b.example/rpc?redacted"; got != want {
		t.Fatalf("RedactedRPCURL() = %q, want %q", got, want)
	}
	if err := ValidateRPCURLs("https://a.example/?key=one,https://u:p@b.example", false); !errors.Is(err, ErrCredentialsInURL) {
		t.Fatalf("credentials in the second provider: err = %v, want ErrCredentialsInURL", err)
	}
	if err := ValidateRPCURLs("https://a.example,http://b.example", false); err == nil {
		t.Fatal("a plain-http second provider was accepted without --allow-insecure-http")
	}
}

// TestRPCURLIsStoredAsValidated: the resolved RPCURL is the trimmed,
// de-duplicated provider list ValidateRPCURLs checked, so code that reads
// RPCURL directly (doctor's single-provider check, rpc.New) never dials a
// value with a stray space that url.Parse would reject.
func TestRPCURLIsStoredAsValidated(t *testing.T) {
	for in, want := range map[string]string{
		" https://a.example ":                    "https://a.example",
		"https://a.example , https://b.example,": "https://a.example,https://b.example",
		"https://a.example,https://a.example":    "https://a.example",
	} {
		c, err := parseCommon(t, nil, "--rpc-url", in)
		if err != nil || c.RPCURL != want {
			t.Errorf("--rpc-url %q: RPCURL = %q, %v; want %q", in, c.RPCURL, err, want)
		}
	}
}
