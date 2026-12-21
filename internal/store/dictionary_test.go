package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Soroban-CII/soroindex/migrations"
)

func TestDataDictionary(t *testing.T) {
	page, err := DataDictionary(context.Background())
	if err != nil {
		t.Fatalf("%v\nadd the missing descriptions to migrations/dictionary.json, then run scripts/gen-data-dictionary.sh", err)
	}
	committed, err := os.ReadFile(filepath.Join("..", "..", "docs", "data-dictionary.md"))
	if err != nil {
		t.Fatalf("docs/data-dictionary.md: %v; run scripts/gen-data-dictionary.sh", err)
	}
	if string(committed) != page {
		t.Fatal("docs/data-dictionary.md is stale; run scripts/gen-data-dictionary.sh")
	}
}

// edit returns migrations/dictionary.json with fn applied to its decoded form.
func edit(t *testing.T, fn func(d map[string]any)) []byte {
	t.Helper()
	var d map[string]any
	if err := json.Unmarshal(migrations.Dictionary, &d); err != nil {
		t.Fatal(err)
	}
	fn(d)
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func columns(d map[string]any, table string) map[string]any {
	return d["tables"].(map[string]any)[table].(map[string]any)["columns"].(map[string]any)
}

func TestDataDictionaryRefusesAMismatch(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(d map[string]any)
		want string
	}{
		{"a column with no entry fails", func(d map[string]any) {
			delete(columns(d, "contracts"), "kind")
		}, "column contracts.kind has no description"},
		{"a blank description fails", func(d map[string]any) {
			columns(d, "wasm")["size_bytes"].(map[string]any)["description"] = "  "
		}, "column wasm.size_bytes has no description"},
		{"an unknown role fails", func(d map[string]any) {
			columns(d, "wasm_claims")["sep"].(map[string]any)["role"] = "trusted"
		}, `column wasm_claims.sep has role "trusted"`},
		{"a described column the schema lacks fails", func(d map[string]any) {
			columns(d, "contracts")["owner"] = map[string]any{"role": "chain", "description": "x"}
		}, "column contracts.owner is described but not in the schema"},
		{"a missing table fails", func(d map[string]any) {
			delete(d["tables"].(map[string]any), "exec_refs")
		}, "table exec_refs has no description"},
		{"a missing view column fails", func(d map[string]any) {
			cols := d["views"].(map[string]any)["claims"].(map[string]any)["columns"].(map[string]any)
			delete(cols, "current")
		}, "column claims.current has no description"},
		{"a sync_state key the store writes must be described", func(d map[string]any) {
			delete(d["sync_state_keys"].(map[string]any), "last_ledger")
		}, `sync_state key "last_ledger" has no description`},
		{"an unknown top-level field fails", func(d map[string]any) {
			d["columns"] = map[string]any{}
		}, "unknown field"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := dataDictionary(context.Background(), edit(t, tc.edit))
			if !errors.Is(err, errDictionary) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want errDictionary mentioning %q", err, tc.want)
			}
		})
	}
}

func TestDataDictionaryCoversEverySchemaObject(t *testing.T) {
	page, err := DataDictionary(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "x.db"), Options{Passphrase: "p"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }() // test database
	rows, err := s.DB.Query(`SELECT name FROM sqlite_master WHERE name NOT LIKE 'sqlite_%' AND sql IS NOT NULL`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }() // read-only cursor
	n := 0
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		n++
		if !strings.Contains(page, name) {
			t.Errorf("schema object %s is not on the page", name)
		}
	}
	if err := rows.Err(); err != nil || n == 0 {
		t.Fatalf("listed %d objects, err %v", n, err)
	}
}
