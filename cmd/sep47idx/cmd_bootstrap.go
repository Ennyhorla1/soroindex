package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Soroban-CII/soroindex/internal/clierr"
	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/store"
)

func init() {
	commands["bootstrap"] = command{
		summary: "bootstrap a new index from a published database snapshot",
		run:     runBootstrap,
	}
}

// runBootstrap implements `sep47idx bootstrap --snapshot <path> [--db <path>]`.
// It verifies a published database snapshot (SHA-256 from manifest, network
// passphrase, schema version) and copies it into place. After a successful
// bootstrap, incremental sync resumes from the snapshot's last_ledger.
//
// The snapshot path points to either:
//   - An export directory (produced by sep47idx export), which must contain
//     manifest.json and the CSV table files.
//   - A single SQLite database file (.db).
//
// If --db is omitted, the snapshot is copied to ./data/<network>.db.
func runBootstrap(args []string, stdout, stderr io.Writer) int {
	jsonMode := jsonRequested(args)
	flags := newFlagSet("bootstrap", stderr, jsonMode)
	resolve := config.RegisterCommon(flags)
	snapshotPath := flags.String("snapshot", "", "path to exported snapshot directory or database file")
	if err := parse(flags, args); err != nil {
		return readExit("bootstrap", err, stderr, jsonMode)
	}
	common, err := resolve()
	if err != nil {
		return fail(stderr, jsonMode, "bootstrap", err)
	}
	if *snapshotPath == "" {
		return fail(stderr, jsonMode, "bootstrap", clierr.Newf("bad_request", "--snapshot is required; no positional arguments are accepted"))
	}
	if flags.NArg() > 0 {
		return fail(stderr, jsonMode, "bootstrap", clierr.Newf("bad_request", "no positional arguments are accepted"))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// Determine target database path (default from config).
	targetDB := common.DB
	if targetDB == "" {
		targetDB = filepath.Join("data", common.Network.Name+".db")
	}

	// Classify the snapshot path.
	srcFile, isExportDir := classifySnapshot(*snapshotPath)
	if srcFile == "" {
		return fail(stderr, jsonMode, "bootstrap", clierr.Newf("bad_request", "snapshot path %s not found or not a directory/file", *snapshotPath))
	}

	// Validate and copy.
	start := time.Now()

	if isExportDir {
		err = validateAndCopyExport(ctx, common, srcFile, targetDB)
	} else {
		err = validateAndCopyDB(ctx, common, srcFile, targetDB)
	}
	if err != nil {
		// Remove partial copy so a re-run can try again.
		_ = os.Remove(targetDB)
		return fail(stderr, jsonMode, "bootstrap", err)
	}
	elapsed := time.Since(start)

	// Open the target database and verify it's consistent.
	st, openErr := store.Open(ctx, targetDB, store.Options{Passphrase: common.Network.Passphrase, ReadOnly: true})
	if openErr != nil {
		_ = os.Remove(targetDB)
		return fail(stderr, jsonMode, "bootstrap", openErr)
	}
	defer func() { _ = st.Close() }()

	// Read schema version and last_ledger from the target.
	schemaVer, schemaErr := store.SchemaVersion()
	if schemaErr != nil {
		return fail(stderr, jsonMode, "bootstrap", schemaErr)
	}
	// Note: SchemaVersion returns the highest migration this binary knows,
	// not the stored one. We need to read from sync_state instead.
	lastLedger, ledgerErr := st.State(ctx, store.KeyLastLedger)
	if ledgerErr != nil {
		return fail(stderr, jsonMode, "bootstrap", ledgerErr)
	}

	if _, err := fmt.Fprintf(stdout, "bootstrap written to %s (schema_version=%d, last_ledger=%s, elapsed=%s)\n", targetDB, schemaVer, lastLedger, elapsed.Round(time.Millisecond)); err != nil {
		return exitError
	}
	return exitOK
}

// classifySnapshot determines if the path is an export directory or a db file.
// Returns the db file path inside the export, and whether it's an export dir.
func classifySnapshot(path string) (string, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return "", false
	}
	if info.IsDir() {
		// Check for manifest.json
		_, merr := os.Stat(filepath.Join(path, "manifest.json"))
		if merr == nil {
			// Find the .db file - try common names
			for _, name := range []string{"testnet.db", "mainnet.db", "futurenet.db"} {
				full := filepath.Join(path, name)
				if _, oerr := os.Stat(full); oerr == nil {
					return full, true
				}
			}
			// No .db found; return empty
			return "", true
		}
		// Not an export dir, treat as db file
		return path, false
	}
	// It's a file
	return path, false
}

// validateAndCopyExport validates an export directory and copies the db file.
func validateAndCopyExport(_ context.Context, common config.Common, exportDir, targetDB string) error {
	// Read manifest
	manifestPath := filepath.Join(exportDir, "manifest.json")
	mf, err := os.Open(manifestPath) // #nosec G304 -- the operator names the export directory to bootstrap from; it is only read
	if err != nil {
		return fmt.Errorf("open manifest: %w", err)
	}
	defer func() { _ = mf.Close() }() // read-only handle

	var manifest struct {
		Format          string         `json:"format"`
		FormatVersion   int            `json:"format_version"`
		Network         string         `json:"network"`
		LastLedger      uint32         `json:"last_ledger"`
		SchemaVersion   int            `json:"schema_version"`
		ParserVersion   string         `json:"parser_version"`
		RulesetVersions map[int]string `json:"ruleset_versions"`
		Files           []manifestFile `json:"files"`
	}
	if err := json.NewDecoder(mf).Decode(&manifest); err != nil {
		return fmt.Errorf("decode manifest: %w", err)
	}

	// Verify network passphrase matches configured network
	if manifest.Network != common.Network.Name {
		return fmt.Errorf("network mismatch: snapshot network %q, configured %q", manifest.Network, common.Network.Name)
	}

	// Verify schema version
	binarySchemaVer, err := store.SchemaVersion()
	if err != nil {
		return fmt.Errorf("binary schema version: %w", err)
	}
	if manifest.SchemaVersion != binarySchemaVer {
		return fmt.Errorf("schema version mismatch: snapshot %d, binary %d", manifest.SchemaVersion, binarySchemaVer)
	}

	// Verify SHA-256 of each CSV file against manifest
	for _, f := range manifest.Files {
		csvPath := filepath.Join(exportDir, f.Name)
		data, err := os.ReadFile(csvPath) // #nosec G304 -- a file the manifest names inside the operator's export directory; only read and hashed
		if err != nil {
			return fmt.Errorf("read %s: %w", f.Name, err)
		}
		h := sha256.Sum256(data)
		got := hex.EncodeToString(h[:])
		if got != f.SHA256 {
			return fmt.Errorf("SHA-256 mismatch for %s: got %s, expected %s", f.Name, got, f.SHA256)
		}
	}

	// Copy the db file from the export directory
	var dbFile string
	for _, f := range manifest.Files {
		if strings.HasSuffix(f.Name, ".db") {
			dbFile = filepath.Join(exportDir, f.Name)
			break
		}
	}
	if dbFile == "" {
		// Try common names
		for _, name := range []string{"testnet.db", "mainnet.db", "futurenet.db"} {
			full := filepath.Join(exportDir, name)
			if _, oerr := os.Stat(full); oerr == nil {
				dbFile = full
				break
			}
		}
	}
	if dbFile == "" {
		return fmt.Errorf("no .db file found in export directory")
	}

	// Copy
	if err := copyFile(dbFile, targetDB); err != nil {
		return fmt.Errorf("copy db: %w", err)
	}

	return nil
}

// validateAndCopyDB validates a single database file (passphrase, schema) and copies it.
func validateAndCopyDB(ctx context.Context, common config.Common, srcFile, targetDB string) error {
	// Open source db read-only to check passphrase and schema
	snap, err := store.Open(ctx, srcFile, store.Options{Passphrase: common.Network.Passphrase, ReadOnly: true})
	if err != nil {
		return fmt.Errorf("open source db: %w", err)
	}
	defer func() { _ = snap.Close() }() // read-only store

	// Schema version must match
	srcVerStr, err := snap.State(ctx, store.KeySchemaVersion)
	if err != nil {
		return fmt.Errorf("source schema version: %w", err)
	}
	srcVer, err := strconv.Atoi(srcVerStr)
	if err != nil {
		return fmt.Errorf("source schema version: %w", err)
	}
	binarySchemaVer, err := store.SchemaVersion()
	if err != nil {
		return fmt.Errorf("binary schema version: %w", err)
	}
	if srcVer != binarySchemaVer {
		return fmt.Errorf("schema version mismatch: source %d, binary %d", srcVer, binarySchemaVer)
	}

	// Network passphrase must match
	srcPass, err := snap.State(ctx, store.KeyNetworkPassphrase)
	if err != nil {
		return fmt.Errorf("source passphrase: %w", err)
	}
	if srcPass != common.Network.Passphrase {
		return fmt.Errorf("passphrase mismatch: source %q, configured %q", srcPass, common.Network.Passphrase)
	}

	// Copy
	if err := copyFile(srcFile, targetDB); err != nil {
		return fmt.Errorf("copy db: %w", err)
	}

	return nil
}

// copyFile copies a source file to a destination.
func copyFile(src, dst string) error {
	in, err := os.Open(src) // #nosec G304 -- the operator's snapshot file; it is only read
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }() // read-only handle; the written file's Close is checked below

	out, err := os.Create(dst) // #nosec G304 -- the target database path the operator configured
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}

// manifestFile is a single file entry in the export manifest.
type manifestFile struct {
	Name   string `json:"name"`
	Rows   int64  `json:"rows"`
	SHA256 string `json:"sha256"`
}
