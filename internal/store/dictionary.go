package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Soroban-CII/soroindex/migrations"
)

// SyncStateKeys lists every sync_state key the store writes. The data
// dictionary must describe each one, and describe no other.
var SyncStateKeys = []string{
	KeyLastLedger, KeyNetworkPassphrase, KeySchemaVersion, KeyRPCURL,
	KeyRulesetVersions, KeyLastProtocol, KeyLedgerCheckpoint, KeyLimits,
}

// errDictionary means migrations/dictionary.json does not describe the
// migrated schema exactly: a column without a description, an unknown role,
// or a description of something the schema does not have.
var errDictionary = errors.New("data dictionary does not match the schema")

type dictColumn struct {
	Role        string `json:"role"`
	Description string `json:"description"`
}

type dictObject struct {
	Description string                `json:"description"`
	Columns     map[string]dictColumn `json:"columns"`
}

type dictionary struct {
	Roles         map[string]string     `json:"roles"`
	Tables        map[string]dictObject `json:"tables"`
	Views         map[string]dictObject `json:"views"`
	SyncStateKeys map[string]string     `json:"sync_state_keys"`
}

// roleOrder is the order roles are listed in; a role not in it is an error.
var roleOrder = []string{"identity", "chain", "declared", "inferred", "verified", "protocol", "informational", "bookkeeping"}

type schemaColumn struct {
	name, typ, dflt string
	notNull         bool
	pk              int
	since           int
	constraints     []string
}

type schemaObject struct {
	name, kind, sql string
	columns         []schemaColumn
	checks          []string // table-level CHECKs
	indexes         []string
	triggers        []string
}

// DataDictionary migrates a new database in a temporary directory and
// returns docs/data-dictionary.md: every table and view, column, type,
// constraint, index and trigger, with the descriptions and trust roles from
// migrations/dictionary.json. It fails with errDictionary, naming each
// problem, when the descriptions and the schema disagree.
func DataDictionary(ctx context.Context) (string, error) {
	return dataDictionary(ctx, migrations.Dictionary)
}

func dataDictionary(ctx context.Context, descJSON []byte) (string, error) {
	var d dictionary
	dec := json.NewDecoder(bytes.NewReader(descJSON))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return "", fmt.Errorf("%w: migrations/dictionary.json: %v", errDictionary, err)
	}
	dir, err := os.MkdirTemp("", "sep47idx-dictionary-")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(dir) }() // a temporary copy; nothing to keep
	s, err := Open(ctx, filepath.Join(dir, "fresh.db"), Options{Passphrase: "data dictionary"})
	if err != nil {
		return "", fmt.Errorf("migrate a fresh database: %w", err)
	}
	defer func() { _ = s.Close() }() // read-only use below
	objs, err := introspect(ctx, s.DB)
	if err != nil {
		return "", err
	}
	since, err := columnOrigins(ctx)
	if err != nil {
		return "", err
	}
	for i := range objs {
		for j := range objs[i].columns {
			objs[i].columns[j].since = since[objs[i].name+"."+objs[i].columns[j].name]
		}
	}
	if err := check(d, objs); err != nil {
		return "", err
	}
	version, err := SchemaVersion()
	if err != nil {
		return "", err
	}
	return render(d, objs, version), nil
}

func introspect(ctx context.Context, db *sql.DB) ([]schemaObject, error) {
	rows, err := db.QueryContext(ctx, `SELECT type, name, sql FROM sqlite_master
WHERE type IN ('table','view') AND name NOT LIKE 'sqlite_%' ORDER BY type, name`)
	if err != nil {
		return nil, err
	}
	var objs []schemaObject
	for rows.Next() {
		var o schemaObject
		if err := rows.Scan(&o.kind, &o.name, &o.sql); err != nil {
			_ = rows.Close() // the scan error is the one to report
			return nil, err
		}
		objs = append(objs, o)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	for i := range objs {
		o := &objs[i]
		if o.columns, err = dictColumns(ctx, db, o.name); err != nil {
			return nil, err
		}
		if o.kind == "table" {
			colChecks, tableChecks := splitConstraints(o.sql, o.columns)
			for j := range o.columns {
				o.columns[j].constraints = colChecks[o.columns[j].name]
			}
			o.checks = tableChecks
		}
		if o.indexes, err = sqlFor(ctx, db, "index", o.name); err != nil {
			return nil, err
		}
		if o.triggers, err = sqlFor(ctx, db, "trigger", o.name); err != nil {
			return nil, err
		}
	}
	return objs, nil
}

func dictColumns(ctx context.Context, db *sql.DB, name string) ([]schemaColumn, error) {
	rows, err := db.QueryContext(ctx, `SELECT name, type, "notnull", dflt_value, pk FROM pragma_table_xinfo(?) ORDER BY cid`, name)
	if err != nil {
		return nil, fmt.Errorf("columns of %s: %w", name, err)
	}
	defer func() { _ = rows.Close() }() // read-only cursor
	var cols []schemaColumn
	for rows.Next() {
		var c schemaColumn
		var dflt sql.NullString
		if err := rows.Scan(&c.name, &c.typ, &c.notNull, &dflt, &c.pk); err != nil {
			return nil, err
		}
		c.dflt = dflt.String
		cols = append(cols, c)
	}
	return cols, rows.Err()
}

// sqlFor returns the CREATE statements of the explicit indexes or triggers
// on a table. Automatic indexes (primary keys) have no SQL and are shown as
// the key instead.
func sqlFor(ctx context.Context, db *sql.DB, kind, table string) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT sql FROM sqlite_master
WHERE type = ? AND tbl_name = ? AND sql IS NOT NULL ORDER BY name`, kind, table)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // read-only cursor
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, dictSQL(s))
	}
	return out, rows.Err()
}

// columnOrigins applies the migrations one at a time to an in-memory
// database and records the first migration in which each table.column
// exists.
func columnOrigins(ctx context.Context) (map[string]int, error) {
	ms, err := loadMigrations()
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", "file:dictionary-origins?mode=memory")
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }() // in-memory scratch database
	db.SetMaxOpenConns(1)
	since := map[string]int{}
	for _, m := range ms {
		if _, err := db.ExecContext(ctx, m.sql); err != nil {
			return nil, fmt.Errorf("apply %s: %w", m.name, err)
		}
		objs, err := introspect(ctx, db)
		if err != nil {
			return nil, err
		}
		for _, o := range objs {
			for _, c := range o.columns {
				if _, ok := since[o.name+"."+c.name]; !ok {
					since[o.name+"."+c.name] = m.version
				}
			}
		}
	}
	return since, nil
}

// stripComments removes "--" comments. The schema has no string literal
// containing "--", which a test of the rendered page would show.
func stripComments(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if j := strings.Index(l, "--"); j >= 0 {
			lines[i] = l[:j]
		}
	}
	return strings.Join(lines, "\n")
}

func dictSQL(s string) string {
	var out []string
	for _, l := range strings.Split(stripComments(s), "\n") {
		if l = strings.TrimRight(l, " \t"); strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// splitConstraints reads a CREATE TABLE statement's body, split at
// top-level commas, and returns the CHECK clauses of each column definition
// and the table-level CHECK clauses.
func splitConstraints(createSQL string, cols []schemaColumn) (map[string][]string, []string) {
	body := stripComments(createSQL)
	open := strings.Index(body, "(")
	closeAt := strings.LastIndex(body, ")")
	if open < 0 || closeAt <= open {
		return nil, nil
	}
	body = body[open+1 : closeAt]
	known := map[string]bool{}
	for _, c := range cols {
		known[c.name] = true
	}
	colChecks := map[string][]string{}
	var tableChecks []string
	for _, seg := range topLevel(body, ',') {
		seg = strings.Join(strings.Fields(seg), " ")
		first, _, _ := strings.Cut(seg, " ")
		checks := checksIn(seg)
		if known[first] {
			colChecks[first] = append(colChecks[first], checks...)
		} else {
			tableChecks = append(tableChecks, checks...)
		}
	}
	return colChecks, tableChecks
}

func topLevel(s string, sep rune) []string {
	var out []string
	depth, start := 0, 0
	for i, r := range s {
		switch {
		case r == '(':
			depth++
		case r == ')':
			depth--
		case r == sep && depth == 0:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

func checksIn(seg string) []string {
	var out []string
	upper := strings.ToUpper(seg)
	for from := 0; ; {
		i := strings.Index(upper[from:], "CHECK")
		if i < 0 {
			return out
		}
		i += from
		j := strings.Index(seg[i:], "(")
		if j < 0 {
			return out
		}
		depth, end := 0, -1
		for k := i + j; k < len(seg) && end < 0; k++ {
			switch seg[k] {
			case '(':
				depth++
			case ')':
				if depth--; depth == 0 {
					end = k
				}
			}
		}
		if end < 0 {
			return out
		}
		out = append(out, "CHECK "+seg[i+j:end+1])
		from = end + 1
	}
}

func check(d dictionary, objs []schemaObject) error {
	var problems []string
	roles := map[string]bool{}
	for _, r := range roleOrder {
		roles[r] = true
		if d.Roles[r] == "" {
			problems = append(problems, fmt.Sprintf("role %q has no description", r))
		}
	}
	for r := range d.Roles {
		if !roles[r] {
			problems = append(problems, fmt.Sprintf("role %q is not one of %v", r, roleOrder))
		}
	}
	seen := map[string]bool{}
	for _, o := range objs {
		group := d.Tables
		if o.kind == "view" {
			group = d.Views
		}
		desc, ok := group[o.name]
		seen[o.kind+":"+o.name] = true
		if !ok || strings.TrimSpace(desc.Description) == "" {
			problems = append(problems, fmt.Sprintf("%s %s has no description", o.kind, o.name))
		}
		for _, c := range o.columns {
			cd, ok := desc.Columns[c.name]
			switch {
			case !ok || strings.TrimSpace(cd.Description) == "":
				problems = append(problems, fmt.Sprintf("column %s.%s has no description", o.name, c.name))
			case !roles[cd.Role]:
				problems = append(problems, fmt.Sprintf("column %s.%s has role %q, want one of %v", o.name, c.name, cd.Role, roleOrder))
			}
		}
		for name := range desc.Columns {
			if !hasColumn(o, name) {
				problems = append(problems, fmt.Sprintf("column %s.%s is described but not in the schema", o.name, name))
			}
		}
	}
	for kind, group := range map[string]map[string]dictObject{"table": d.Tables, "view": d.Views} {
		for name := range group {
			if !seen[kind+":"+name] {
				problems = append(problems, fmt.Sprintf("%s %s is described but not in the schema", kind, name))
			}
		}
	}
	want := map[string]bool{}
	for _, k := range SyncStateKeys {
		want[k] = true
		if strings.TrimSpace(d.SyncStateKeys[k]) == "" {
			problems = append(problems, fmt.Sprintf("sync_state key %q has no description", k))
		}
	}
	for k := range d.SyncStateKeys {
		if !want[k] {
			problems = append(problems, fmt.Sprintf("sync_state key %q is described but the store does not write it", k))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	sort.Strings(problems)
	return fmt.Errorf("%w:\n  %s", errDictionary, strings.Join(problems, "\n  "))
}

func hasColumn(o schemaObject, name string) bool {
	for _, c := range o.columns {
		if c.name == name {
			return true
		}
	}
	return false
}

func cell(s string) string { return strings.ReplaceAll(s, "|", `\|`) }

func render(d dictionary, objs []schemaObject, version int) string {
	var b strings.Builder
	b.WriteString("# Data dictionary\n\n")
	b.WriteString("<!-- Generated by scripts/gen-data-dictionary.sh. Do not edit: descriptions live in migrations/dictionary.json. -->\n\n")
	fmt.Fprintf(&b, "Every table, view, column, constraint, index and trigger in the index database at schema version %d. ", version)
	b.WriteString("This page is generated from a freshly migrated database, so it matches what `sync` creates. ")
	b.WriteString("Descriptions and roles come from [`migrations/dictionary.json`](https://github.com/Soroban-CII/soroindex/blob/main/migrations/dictionary.json); ")
	b.WriteString("a test fails when a column has no description or this page is stale. Regenerate it with `scripts/gen-data-dictionary.sh`.\n\n")
	b.WriteString("The schema itself is fixed: changing it needs operator approval (see [CONTRIBUTING](contributing.md)). ")
	b.WriteString("*Since* is the migration that added the column, which tells you what an older backup holds.\n\n")
	b.WriteString("## Roles\n\n")
	b.WriteString("Each column has one role, which says whether it carries trust. Only the `declared`, `inferred`, `verified` and `protocol` roles feed a [trust tier](trust-tiers.md).\n\n")
	b.WriteString("| Role | Meaning |\n| --- | --- |\n")
	for _, r := range roleOrder {
		fmt.Fprintf(&b, "| `%s` | %s |\n", r, cell(d.Roles[r]))
	}
	for _, kind := range []string{"table", "view"} {
		if kind == "table" {
			b.WriteString("\n## Tables\n")
		} else {
			b.WriteString("\n## Views\n")
		}
		for _, o := range objs {
			if o.kind != kind {
				continue
			}
			desc := d.Tables[o.name]
			if kind == "view" {
				desc = d.Views[o.name]
			}
			fmt.Fprintf(&b, "\n### `%s`\n\n%s\n\n", o.name, desc.Description)
			if kind == "table" {
				b.WriteString("| Column | Type | Null | Default | Key | Since | Role | Description |\n| --- | --- | --- | --- | --- | --- | --- | --- |\n")
			} else {
				b.WriteString("| Column | Since | Role | Description |\n| --- | --- | --- | --- |\n")
			}
			for _, c := range o.columns {
				cd := desc.Columns[c.name]
				text := cell(cd.Description)
				if kind == "view" {
					fmt.Fprintf(&b, "| `%s` | %04d | `%s` | %s |\n", c.name, c.since, cd.Role, text)
					continue
				}
				null := "yes"
				if c.notNull || c.pk > 0 {
					null = "no"
				}
				key := ""
				if c.pk > 0 {
					key = fmt.Sprintf("PK %d", c.pk)
				}
				for _, ch := range c.constraints {
					text += fmt.Sprintf("<br>`%s`", cell(ch))
				}
				dflt := ""
				if c.dflt != "" {
					dflt = "`" + cell(c.dflt) + "`"
				}
				typ := c.typ
				if typ == "" {
					typ = "(none)"
				}
				fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s | %04d | `%s` | %s |\n", c.name, typ, null, dflt, key, c.since, cd.Role, text)
			}
			if len(o.checks) > 0 {
				b.WriteString("\nTable constraints:\n\n")
				for _, ch := range o.checks {
					fmt.Fprintf(&b, "- `%s`\n", ch)
				}
			}
			if len(o.indexes) > 0 {
				b.WriteString("\nIndexes:\n\n```sql\n" + strings.Join(o.indexes, ";\n") + ";\n```\n")
			}
			if len(o.triggers) > 0 {
				b.WriteString("\nTriggers:\n\n```sql\n" + strings.Join(o.triggers, ";\n\n") + ";\n```\n")
			}
			if kind == "view" {
				b.WriteString("\nDefinition:\n\n```sql\n" + dictSQL(o.sql) + ";\n```\n")
			}
			if o.name == "sync_state" {
				b.WriteString("\nKeys:\n\n| Key | Meaning |\n| --- | --- |\n")
				keys := append([]string(nil), SyncStateKeys...)
				sort.Strings(keys)
				for _, k := range keys {
					fmt.Fprintf(&b, "| `%s` | %s |\n", k, cell(d.SyncStateKeys[k]))
				}
			}
		}
	}
	return b.String()
}
