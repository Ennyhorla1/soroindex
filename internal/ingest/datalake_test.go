package ingest

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const testMainnetPassphrase = "Public Global Stellar Network ; September 2015"

// knownContractID is a valid C... strkey (32 zero bytes encoded in base32 with
// the contract version byte). Used across datalake tests as a fixture value.
const knownContractID = "CAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAABSC4"

func TestDataLakeSourceRequiresPassphrase(t *testing.T) {
	src := &DataLakeSource{R: strings.NewReader(""), Passphrase: ""}
	_, err := src.Contracts(context.Background())
	if !errors.Is(err, ErrMissingPassphrase) {
		t.Fatalf("want ErrMissingPassphrase, got %v", err)
	}
}

func TestDataLakeSourceName(t *testing.T) {
	src := &DataLakeSource{Passphrase: testMainnetPassphrase, AsOfLedger: 12345}
	name := src.Name()
	if !strings.Contains(name, "hubble-export") {
		t.Fatalf("unexpected name: %q", name)
	}
	if !strings.Contains(name, "12345") {
		t.Fatalf("AsOfLedger not in name: %q", name)
	}
}

func TestDataLakeSourceEmptyFile(t *testing.T) {
	src := &DataLakeSource{R: strings.NewReader(""), Passphrase: testMainnetPassphrase}
	_, err := src.Contracts(context.Background())
	if err == nil {
		t.Fatal("expected error for empty file")
	}
}

func TestDataLakeSourceMissingIDColumn(t *testing.T) {
	csv := "wasm_hash\naabbcc\n"
	src := &DataLakeSource{R: strings.NewReader(csv), Passphrase: testMainnetPassphrase}
	_, err := src.Contracts(context.Background())
	if err == nil || !strings.Contains(err.Error(), "contract_id") {
		t.Fatalf("want missing contract_id column error, got %v", err)
	}
}

func TestDataLakeSourceHeaderOnly(t *testing.T) {
	csv := "contract_id,wasm_hash\n"
	src := &DataLakeSource{R: strings.NewReader(csv), Passphrase: testMainnetPassphrase}
	rows, err := src.Contracts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("want 0 rows, got %d", len(rows))
	}
}

func TestDataLakeSourceDeduplicates(t *testing.T) {
	hash := strings.Repeat("a", 64)
	csv := "contract_id,wasm_hash\n" +
		knownContractID + "," + hash + "\n" +
		knownContractID + "," + hash + "\n" // duplicate
	src := &DataLakeSource{R: strings.NewReader(csv), Passphrase: testMainnetPassphrase}
	rows, err := src.Contracts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("want 1 row (dedup), got %d", len(rows))
	}
	if rows[0].ContractID != knownContractID {
		t.Fatalf("unexpected contract ID: %q", rows[0].ContractID)
	}
	if rows[0].WasmHash != hash {
		t.Fatalf("unexpected wasm hash: %q", rows[0].WasmHash)
	}
}

func TestDataLakeSourceExtraColumnsIgnored(t *testing.T) {
	csv := "extra1,contract_id,extra2,wasm_hash,extra3\n" +
		"ignore," + knownContractID + ",ignore," + strings.Repeat("b", 64) + ",ignore\n"
	src := &DataLakeSource{R: strings.NewReader(csv), Passphrase: testMainnetPassphrase}
	rows, err := src.Contracts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ContractID != knownContractID {
		t.Fatalf("unexpected rows: %+v", rows)
	}
}

func TestDataLakeSourceBOMPrefix(t *testing.T) {
	// BOM at start of file (Excel CSV export convention)
	csv := "\xef\xbb\xbfcontract_id,wasm_hash\n" + knownContractID + ",\n"
	src := &DataLakeSource{R: strings.NewReader(csv), Passphrase: testMainnetPassphrase}
	rows, err := src.Contracts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("want 1 row, got %d: %+v", len(rows), rows)
	}
}

func TestDataLakeSourceInvalidContractID(t *testing.T) {
	csv := "contract_id,wasm_hash\nnot-a-contract-id,\n"
	src := &DataLakeSource{R: strings.NewReader(csv), Passphrase: testMainnetPassphrase}
	_, err := src.Contracts(context.Background())
	if err == nil {
		t.Fatal("expected error for invalid contract ID")
	}
}

func TestDataLakeSourceHashLowercased(t *testing.T) {
	upperHash := strings.Repeat("A", 64)
	csv := "contract_id,wasm_hash\n" + knownContractID + "," + upperHash + "\n"
	src := &DataLakeSource{R: strings.NewReader(csv), Passphrase: testMainnetPassphrase}
	rows, err := src.Contracts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].WasmHash != strings.ToLower(upperHash) {
		t.Fatalf("hash not lowercased: %q", rows[0].WasmHash)
	}
}

func TestDataLakeSourceIDColumnOnly(t *testing.T) {
	csv := "contract_id\n" + knownContractID + "\n"
	src := &DataLakeSource{R: strings.NewReader(csv), Passphrase: testMainnetPassphrase}
	rows, err := src.Contracts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ContractID != knownContractID || rows[0].WasmHash != "" {
		t.Fatalf("unexpected rows: %+v", rows)
	}
}

// Rows is the BackfillSource half of DataLakeSource (#303). Its contract is
// that the whole export is parsed before fn sees a single row, so a malformed
// file seeds nothing rather than half a network.
func TestDataLakeSourceRows(t *testing.T) {
	ctx := context.Background()
	csv := "contract_id,wasm_hash\n" + knownContractID + ",\n"

	t.Run("calls fn once per row, in order", func(t *testing.T) {
		src := &DataLakeSource{R: strings.NewReader(csv), Passphrase: testMainnetPassphrase}
		var seen []string
		if err := src.Rows(ctx, func(r SeedRow) error {
			seen = append(seen, r.ContractID)
			return nil
		}); err != nil {
			t.Fatalf("Rows: %v", err)
		}
		if len(seen) != 1 || seen[0] != knownContractID {
			t.Errorf("rows = %v, want the one contract", seen)
		}
	})

	t.Run("a parse error reaches the caller before fn does", func(t *testing.T) {
		src := &DataLakeSource{
			R:          strings.NewReader("contract_id,wasm_hash\nnot-a-contract-id,\n"),
			Passphrase: testMainnetPassphrase,
		}
		called := false
		err := src.Rows(ctx, func(SeedRow) error {
			called = true
			return nil
		})
		if err == nil {
			t.Fatal("Rows over a malformed export = nil error, want one")
		}
		if called {
			t.Error("fn was called for a malformed export: a bad file must seed nothing")
		}
	})

	t.Run("a missing passphrase is reported before anything is read", func(t *testing.T) {
		src := &DataLakeSource{R: strings.NewReader(csv)}
		if err := src.Rows(ctx, func(SeedRow) error {
			t.Fatal("fn ran without a passphrase")
			return nil
		}); !errors.Is(err, ErrMissingPassphrase) {
			t.Errorf("error = %v, want ErrMissingPassphrase", err)
		}
	})

	t.Run("fn's error stops the walk and is returned", func(t *testing.T) {
		two := "contract_id,wasm_hash\n" + knownContractID + ",\n" + knownContractID + ",\n"
		src := &DataLakeSource{R: strings.NewReader(two), Passphrase: testMainnetPassphrase}
		want := errors.New("caller gave up")
		calls := 0
		err := src.Rows(ctx, func(SeedRow) error {
			calls++
			return want
		})
		if !errors.Is(err, want) {
			t.Fatalf("error = %v, want the caller's", err)
		}
		if calls != 1 {
			t.Errorf("fn was called %d times, want the walk to stop at the first error", calls)
		}
	})

	t.Run("a cancelled context stops the walk", func(t *testing.T) {
		src := &DataLakeSource{R: strings.NewReader(csv), Passphrase: testMainnetPassphrase}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if err := src.Rows(cancelled, func(SeedRow) error {
			t.Fatal("fn ran under a cancelled context")
			return nil
		}); !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v, want context.Canceled", err)
		}
	})
}
