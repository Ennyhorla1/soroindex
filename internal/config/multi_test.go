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

func TestValidateRPCURLNetworkMap(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		wantErr     bool
	}{
		{"a map of plain URLs is accepted", "mainnet=https://m.example,testnet=https://t.example", false},
		{"credentials in any entry are rejected", "mainnet=https://m.example,testnet=https://u:p@t.example", true},
		{"a URL with a query is still one URL", "https://rpc.example/?key=abc", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateRPCURL(tc.value); (err != nil) != tc.wantErr {
				t.Fatalf("ValidateRPCURL(%q) = %v", tc.value, err)
			}
		})
	}
}
