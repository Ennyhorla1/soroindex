package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
)

// MaxConfigFileBytes bounds a config file. Real files are a few hundred
// bytes; the cap keeps a wrong path (a log, a database) from being read whole
// into memory before the JSON decoder rejects it.
const MaxConfigFileBytes = 1 << 20

// ErrConfigFileTooLarge means the config file exceeded MaxConfigFileBytes.
var ErrConfigFileTooLarge = errors.New("config file exceeds the size limit")

// secretFlags names flags that must not come from a config file.
// RPC authentication, when added, stays env-only so operators cannot
// accidentally commit credentials in a versioned config file.
var secretFlags = map[string]bool{
	// Currently empty: no authentication flags exist yet.
	// Add entries here (e.g. "rpc-auth-token") when authentication flags
	// are introduced; they will then be accepted only from the environment
	// or the command line, never from a file.
}

// ApplyFile reads a JSON config file at path and sets each flag from it,
// unless the flag was already set on the command line. Unknown JSON keys
// are errors that name the key. Flags named in secretFlags are silently
// skipped so secrets never come from a file.
//
// The file uses flag names as JSON keys. Values are JSON strings, booleans,
// or numbers; durations must be JSON strings (e.g. "rpc-timeout": "30s").
//
// ApplyFile must be called after fs.Parse and before ApplyEnv so that the
// final precedence is: flags > env > file > defaults.
func ApplyFile(fs *flag.FlagSet, path string) error {
	if path == "" {
		return nil
	}
	f, err := os.Open(path) // #nosec G304 -- operator-supplied config path
	if err != nil {
		return fmt.Errorf("config file: %w", err)
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(io.LimitReader(f, MaxConfigFileBytes+1))
	if err != nil {
		return fmt.Errorf("config file %s: %w", path, err)
	}
	return applyFileBytes(fs, path, data)
}

// applyFileBytes is ApplyFile after the read, split out so the fuzz target
// can drive it without touching the filesystem.
func applyFileBytes(fs *flag.FlagSet, path string, data []byte) error {
	if len(data) > MaxConfigFileBytes {
		return fmt.Errorf("config file %s: %w (%d bytes)", path, ErrConfigFileTooLarge, MaxConfigFileBytes)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		var syn *json.SyntaxError
		var typ *json.UnmarshalTypeError
		switch {
		case errors.As(err, &syn):
			line, col := lineCol(data, int(syn.Offset))
			return fmt.Errorf("config file %s:%d:%d: %w", path, line, col, err)
		case errors.As(err, &typ):
			line, col := lineCol(data, int(typ.Offset))
			return fmt.Errorf("config file %s:%d:%d: %w", path, line, col, err)
		}
		return fmt.Errorf("config file %s: %w", path, err)
	}
	if raw == nil {
		return fmt.Errorf("config file %s: top-level value must be a JSON object", path)
	}

	// Build the set of flags the FlagSet knows about.
	known := map[string]bool{}
	fs.VisitAll(func(fl *flag.Flag) { known[fl.Name] = true })

	// Validate every key before applying any, so the file is accepted or
	// rejected atomically. The "config" key is silently allowed but ignored
	// to prevent errors on a file that names its own path.
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if k == "config" {
			continue
		}
		if !known[k] {
			return fmt.Errorf("config file %s:%s: unknown key %q", path, keyLocation(data, k), k)
		}
	}

	// Build the set of flags already set on the command line.
	cmdline := map[string]bool{}
	fs.Visit(func(fl *flag.Flag) { cmdline[fl.Name] = true })

	for _, k := range keys {
		v := raw[k]
		if k == "config" || cmdline[k] || secretFlags[k] {
			continue
		}
		s, err := jsonToFlagString(v)
		if err != nil {
			return fmt.Errorf("config file %s:%s: key %q: %w", path, keyLocation(data, k), k, err)
		}
		if err := fs.Set(k, s); err != nil {
			return fmt.Errorf("config file %s:%s: key %q: %w", path, keyLocation(data, k), k, err)
		}
	}
	return nil
}

// jsonToFlagString converts a JSON value to the string accepted by flag.Set.
// Strings pass through unchanged; booleans become "true" or "false"; numbers
// use their raw JSON text so integers are not rounded through float64.
func jsonToFlagString(raw json.RawMessage) (string, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, nil
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err == nil {
		if b {
			return "true", nil
		}
		return "false", nil
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err == nil {
		return n.String(), nil
	}
	return "", errors.New("value must be a JSON string, boolean, or number")
}

// lineCol converts a byte offset into 1-based line and column numbers, so an
// error can point at the place to fix. An offset past the end clamps to it.
func lineCol(data []byte, offset int) (line, col int) {
	offset = max(0, min(offset, len(data)))
	line, col = 1, 1
	for _, b := range data[:offset] {
		if b == '\n' {
			line, col = line+1, 1
		} else {
			col++
		}
	}
	return line, col
}

// keyLocation is "line:col" of the first quoted occurrence of key in the
// file, which is where a top-level key is written in a flat config object.
func keyLocation(data []byte, key string) string {
	i := bytes.Index(data, []byte(strconv.Quote(key)))
	if i < 0 {
		return "?"
	}
	line, col := lineCol(data, i)
	return strconv.Itoa(line) + ":" + strconv.Itoa(col)
}
