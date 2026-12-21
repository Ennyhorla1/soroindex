package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/ingest"
	"github.com/Soroban-CII/soroindex/internal/rpc"
	"github.com/stellar/go-stellar-sdk/xdr"
)

func TestWorldServesEveryFixtureContract(t *testing.T) {
	w, err := loadWorld("../../testdata/wasm")
	if err != nil {
		t.Fatal(err)
	}
	if len(w.contracts) != len(fixtures) || len(w.instances) != len(fixtures) {
		t.Fatalf("%d contracts, %d instances, want %d", len(w.contracts), len(w.instances), len(fixtures))
	}
	keys := []string{"AAAAAA=="} // a key the network does not hold
	for k := range w.instances {
		keys = append(keys, k)
	}
	params, _ := json.Marshal(map[string]any{"keys": keys})
	res, err := w.result("getLedgerEntries", params)
	if err != nil {
		t.Fatal(err)
	}
	entries := res.(rpc.LedgerEntries).Entries
	if len(entries) != len(fixtures) {
		t.Fatalf("%d entries, want %d: an unknown key must be absent", len(entries), len(fixtures))
	}
	kinds := map[string]int{}
	for _, e := range entries {
		var data xdr.LedgerEntryData
		if err := xdr.SafeUnmarshalBase64(e.XDR, &data); err != nil {
			t.Fatal(err)
		}
		inst, err := ingest.DecodeInstance(*data.ContractData)
		if err != nil {
			t.Fatal(err)
		}
		kinds[string(inst.Kind)]++
		if inst.Kind == ingest.KindSAC && inst.SACAsset != "native" {
			t.Fatalf("SAC asset %q, want native", inst.SACAsset)
		}
	}
	if kinds["sac"] != 1 || kinds["wasm"] != len(fixtures)-1 {
		t.Fatalf("kinds = %v", kinds)
	}
}

func TestSeedIsStable(t *testing.T) {
	w, err := loadWorld("../../testdata/wasm")
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := w.printSeed(&b); err != nil {
		t.Fatal(err)
	}
	// docs/tutorial_sep41.md quotes these IDs; they must never change.
	for _, want := range []string{
		"CC5EUYUEOJZODB5U43YVIZBQBTULL2FY75UAVVVPX5YYQ3S7AKUUUNM3,token-full-sep",
		"CALXPQL5AAUT2EITGAFWEO4RVPXGFPODRKIVJ6EXFHPNNHK6HBLIV3YC,native-sac",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("seed lacks %q:\n%s", want, b.String())
		}
	}
}

func TestUnsupportedMethodFails(t *testing.T) {
	w := &world{}
	if _, err := w.result("sendTransaction", nil); err == nil {
		t.Fatal("an unsupported method was answered")
	}
}
