package sepmeta

import (
	"bytes"
	"fmt"
	"sort"
	"unicode/utf8"
)

const (
	exportSectionID = 7
	// exportKindFunc is the Wasm external kind of a function export.
	exportKindFunc = 0
	// minExportEncodedBytes is the smallest one export entry can be: a
	// one-byte name length, a one-byte kind and a one-byte index. It bounds
	// the declared export count by the bytes the section really has.
	minExportEncodedBytes = 3
)

// ReadExports returns the names of the functions a Wasm module exports, read
// from its export section. The section is a list of names, kinds and indices;
// no function body and no code section is decoded, so nothing executes.
//
// It applies the same checks as ReadCustomSections: the magic and version, the
// module size, the section count, the section size (MaxSectionBytes), and
// every LEB128 length against the bytes remaining before anything is
// allocated. A module without an export section returns an empty list.
//
// Why it exists: the contract spec is metadata written at build time, and
// nothing ties it to what the module exports. Comparing the two stops the
// inferred tier from crediting a function the contract does not provide.
func ReadExports(wasm []byte, lim Limits) ([]string, error) {
	lim = lim.withDefaults()
	if len(wasm) > lim.MaxWasmBytes {
		return nil, &LimitError{Limit: "MaxWasmBytes", Max: lim.MaxWasmBytes, Got: len(wasm)}
	}
	if !bytes.HasPrefix(wasm, wasmHeader) {
		return nil, ErrNotWasm
	}
	var names []string
	seen := false
	r := reader{buf: wasm, off: len(wasmHeader)}
	for count := 0; r.remaining() > 0; count++ {
		if count >= lim.MaxSections {
			return nil, &LimitError{Limit: "MaxSections", Max: lim.MaxSections, Got: count + 1}
		}
		start := r.off
		id, err := r.byte()
		if err != nil {
			return nil, fmt.Errorf("section at offset %d: %w", start, err)
		}
		payload, err := r.sized()
		if err != nil {
			return nil, fmt.Errorf("section id %d at offset %d: %w", id, start, err)
		}
		if id == customSectionID {
			// Check the name as ReadCustomSections does, so the two
			// readers accept and reject the same modules: an export list
			// is never returned for a module the section reader refuses.
			pr := reader{buf: payload}
			name, err := pr.sized()
			if err != nil {
				return nil, fmt.Errorf("custom section name at offset %d: %w", start, err)
			}
			if !utf8.Valid(name) {
				return nil, fmt.Errorf("custom section name at offset %d: %w: name is not UTF-8", start, ErrMalformed)
			}
			continue
		}
		if id != exportSectionID {
			continue
		}
		if seen {
			return nil, fmt.Errorf("export section at offset %d: %w: more than one export section", start, ErrMalformed)
		}
		seen = true
		if len(payload) > lim.MaxSectionBytes {
			return nil, &LimitError{Limit: "MaxSectionBytes", Max: lim.MaxSectionBytes, Got: len(payload)}
		}
		names, err = parseExports(payload, lim)
		if err != nil {
			return nil, fmt.Errorf("export section at offset %d: %w", start, err)
		}
	}
	return names, nil
}

func parseExports(payload []byte, lim Limits) ([]string, error) {
	pr := reader{buf: payload}
	n, err := pr.u32()
	if err != nil {
		return nil, err
	}
	// The count is checked against the bytes the section has before it sizes
	// anything, and against the same cap that bounds spec entries.
	if int64(n) > int64(pr.remaining())/minExportEncodedBytes {
		return nil, fmt.Errorf("%w: %d exports declared, at most %d fit", ErrTruncated, n, pr.remaining()/minExportEncodedBytes)
	}
	if int(n) > lim.MaxTypeEntries {
		return nil, &LimitError{Limit: "MaxTypeEntries", Max: lim.MaxTypeEntries, Got: int(n)}
	}
	var funcs []string
	for i := uint32(0); i < n; i++ {
		name, err := pr.sized()
		if err != nil {
			return nil, fmt.Errorf("export %d name: %w", i, err)
		}
		if !utf8.Valid(name) {
			return nil, fmt.Errorf("export %d: %w: name is not UTF-8", i, ErrMalformed)
		}
		kind, err := pr.byte()
		if err != nil {
			return nil, fmt.Errorf("export %d kind: %w", i, err)
		}
		if _, err := pr.u32(); err != nil {
			return nil, fmt.Errorf("export %d index: %w", i, err)
		}
		if kind == exportKindFunc {
			funcs = append(funcs, string(name))
		}
	}
	if pr.remaining() != 0 {
		return nil, fmt.Errorf("%w: %d bytes after the last export", ErrMalformed, pr.remaining())
	}
	return funcs, nil
}

// SpecExportDiff compares the functions the spec lists with the functions the
// module exports. SpecNotExported are spec functions with no export: the spec
// advertises something the module does not provide. ExportedNotInSpec are
// exports with no spec entry. Both lists are sorted and free of duplicates.
//
// The Soroban SDK exports a placeholder function named "_" in every contract;
// it is not an interface function and is left out of ExportedNotInSpec.
type SpecExportDiff struct {
	SpecNotExported   []string `json:"spec_not_exported"`
	ExportedNotInSpec []string `json:"exported_not_in_spec"`
}

// DiffSpecExports computes the SpecExportDiff for a spec and an export list.
func DiffSpecExports(spec []FnSig, exports []string) SpecExportDiff {
	exp := make(map[string]bool, len(exports))
	for _, e := range exports {
		exp[e] = true
	}
	inSpec := make(map[string]bool, len(spec))
	d := SpecExportDiff{SpecNotExported: []string{}, ExportedNotInSpec: []string{}}
	for _, f := range spec {
		if inSpec[f.Name] {
			continue
		}
		inSpec[f.Name] = true
		if !exp[f.Name] {
			d.SpecNotExported = append(d.SpecNotExported, f.Name)
		}
	}
	done := map[string]bool{}
	for _, e := range exports {
		if e == "_" || inSpec[e] || done[e] {
			continue
		}
		done[e] = true
		d.ExportedNotInSpec = append(d.ExportedNotInSpec, e)
	}
	sort.Strings(d.SpecNotExported)
	sort.Strings(d.ExportedNotInSpec)
	return d
}

// ExportedOnly returns the spec functions the module exports, in spec order.
// A function the module does not export is dropped, so a matcher fed this list
// never credits an interface the contract cannot serve.
func ExportedOnly(spec []FnSig, exports []string) []FnSig {
	exp := make(map[string]bool, len(exports))
	for _, e := range exports {
		exp[e] = true
	}
	out := make([]FnSig, 0, len(spec))
	for _, f := range spec {
		if exp[f.Name] {
			out = append(out, f)
		}
	}
	return out
}
