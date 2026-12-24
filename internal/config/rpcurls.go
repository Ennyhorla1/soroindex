package config

import "strings"

// urlList is the value of a repeatable --rpc-url flag. Every occurrence is
// kept, in the order given, and the whole list reads back as one comma
// separated string, which is also the SEP47IDX_RPC_URL format. One URL keeps
// its old meaning, and a mainnet=...,testnet=... map still passes through as
// the single value it always was.
type urlList []string

// String implements flag.Value.
func (u *urlList) String() string {
	if u == nil {
		return ""
	}
	return strings.Join(*u, ",")
}

// Set implements flag.Value by appending, so repeating the flag adds a
// provider instead of replacing the earlier one.
func (u *urlList) Set(v string) error {
	*u = append(*u, v)
	return nil
}

// SplitRPCURLs returns the ordered, de-duplicated provider URLs in a
// --rpc-url value: the comma separated entries, blanks dropped. A multi-network
// map (mainnet=...) is not a provider list and is returned whole. A URL may
// carry "=" in its query, so the map test is rpcValueIsNetworkMap, the one
// ValidateRPCURLs uses: what is validated per provider is what is dialed.
func SplitRPCURLs(value string) []string {
	if rpcValueIsNetworkMap(value) {
		return []string{value}
	}
	var out []string
	seen := map[string]bool{}
	for _, p := range strings.Split(value, ",") {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// RPCURLs returns the configured providers in preference order: the first is
// tried first and the rest are failover candidates.
func (c Common) RPCURLs() []string { return SplitRPCURLs(c.RPCURL) }
