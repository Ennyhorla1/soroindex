// Command datadictionary writes docs/data-dictionary.md from a freshly
// migrated database and migrations/dictionary.json. Run it through
// scripts/gen-data-dictionary.sh; a store test fails when the committed page
// is stale or a column has no description.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/Soroban-CII/soroindex/internal/store"
)

func main() {
	page, err := store.DataDictionary(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if _, err := os.Stdout.WriteString(page); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
