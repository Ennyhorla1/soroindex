package config

import "testing"

func TestParseNetworkMap(t *testing.T) {
	got, err := ParseNetworkMap("mainnet=./data/mainnet.db, testnet=./data/testnet.db")
	if err != nil || got["mainnet"] != "./data/mainnet.db" || got["testnet"] != "./data/testnet.db" || len(got) != 2 {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, value := range []string{
		"",
		"mainnet",
		"mainnet=",
		"devnet=./x.db",
		"mainnet=a,mainnet=b",
		"mainnet=a,,",
	} {
		if _, err := ParseNetworkMap(value); err == nil {
			t.Fatalf("%q accepted", value)
		}
	}
	if !IsNetworkMap("mainnet=x") || IsNetworkMap("./data/testnet.db") {
		t.Fatal("IsNetworkMap")
	}
}

func TestParseNetworkRateLimits(t *testing.T) {
	got, err := ParseNetworkRateLimits("mainnet=60, testnet=0")
	if err != nil || len(got) != 2 || got["mainnet"] != 60 || got["testnet"] != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
	if got, err := ParseNetworkRateLimits("  "); err != nil || got != nil {
		t.Fatalf("empty value: got %v, %v; want no overrides", got, err)
	}
	for _, value := range []string{
		"mainnet=-1",
		"mainnet=ten",
		"mainnet=1.5",
		"mainnet=99999999999999999999",
		"devnet=10",
		"mainnet=1,mainnet=2",
		"60",
	} {
		if _, err := ParseNetworkRateLimits(value); err == nil {
			t.Errorf("%q accepted", value)
		}
	}
}

func TestValidateRPCURLNetworkMap(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		wantErr     bool
	}{
		{"a map of plain URLs is accepted", "mainnet=https://m.example,testnet=https://t.example", false},
		{"credentials in any entry are rejected", "mainnet=https://m.example,testnet=https://u:p@t.example", true},
		{"a URL with a query is still one URL", "https://rpc.example/?key=abc", false},
		{"credentials in a URL with a query are rejected", "https://u:p@rpc.example/?key=abc", true},
		{"a malformed map is rejected, not read as one URL", "devnet=https://u:p@d.example", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateRPCURLs(tc.value, false); (err != nil) != tc.wantErr {
				t.Fatalf("ValidateRPCURLs(%q) = %v", tc.value, err)
			}
		})
	}
}
