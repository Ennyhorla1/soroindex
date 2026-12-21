// Package migrations embeds the numbered SQL migrations (NNNN_name.sql) that
// internal/store applies in order. A migration is never edited after it
// ships; changes go in a new, higher-numbered file.
package migrations

import "embed"

// FS holds every *.sql migration.
//
//go:embed *.sql
var FS embed.FS

// Dictionary is the description of every table, column and sync_state key
// in the migrated schema. docs/data-dictionary.md is generated from it and
// the schema together (scripts/gen-data-dictionary.sh), and a store test
// fails when a column has no description or the page is stale. It is not a
// migration: editing it changes no checksum.
//
//go:embed dictionary.json
var Dictionary []byte
