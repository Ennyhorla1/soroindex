package sepmeta

import (
	"bytes"
	"errors"
	"reflect"
	"testing"
)

// exportSection returns the payload offset and length of the export section
// of a module, so tests can edit it in place.
func exportSection(t testing.TB, wasm []byte) (off, n int) {
	t.Helper()
	r := reader{buf: wasm, off: len(wasmHeader)}
	for r.remaining() > 0 {
		id, err := r.byte()
		if err != nil {
			t.Fatal(err)
		}
		size, err := r.u32()
		if err != nil {
			t.Fatal(err)
		}
		if id == exportSectionID {
			return r.off, int(size)
		}
		r.off += int(size)
	}
	t.Fatal("no export section")
	return 0, 0
}

// renameExport changes one export name to a same-length name inside the export
// section only (the spec section holds the same text and is left alone). The
// module stays valid; only what it exports changes. This is how the golden
// negative cases below are derived from the committed fixtures.
func renameExport(t testing.TB, wasm []byte, from, to string) []byte {
	t.Helper()
	if len(from) != len(to) {
		t.Fatal("names must have the same length")
	}
	out := append([]byte(nil), wasm...)
	off, n := exportSection(t, out)
	sec := out[off : off+n]
	i := bytes.Index(sec, append([]byte{byte(len(from))}, from...)) // #nosec G115 -- export names in these fixtures are a few bytes, one LEB128 byte
	if i < 0 {
		t.Fatalf("export %q not found", from)
	}
	copy(sec[i+1:], to)
	return out
}

func TestReadExportsListsFunctionExports(t *testing.T) {
	got, err := ReadExports(fixture(t, "token_full_sep.wasm"), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, n := range got {
		have[n] = true
	}
	for _, want := range []string{"allowance", "approve", "balance", "transfer", "transfer_from", "burn", "burn_from", "decimals", "name", "symbol"} {
		if !have[want] {
			t.Errorf("export %q missing from %v", want, got)
		}
	}
}

// Golden direction 1: a spec entry with no export.
func TestDiffSpecExportsSpecEntryWithoutExport(t *testing.T) {
	w := renameExport(t, fixture(t, "token_full_sep.wasm"), "burn", "burx")
	exports, err := ReadExports(w, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	spec := specFns(t, w)
	d := DiffSpecExports(spec, exports)
	if !reflect.DeepEqual(d.SpecNotExported, []string{"burn"}) {
		t.Fatalf("SpecNotExported = %v, want [burn]", d.SpecNotExported)
	}
	// Dropping it before matching is what keeps the inferred tier honest.
	for _, f := range ExportedOnly(spec, exports) {
		if f.Name == "burn" {
			t.Fatal("ExportedOnly kept a function the module does not export")
		}
	}
	if len(ExportedOnly(spec, exports)) != len(spec)-1 {
		t.Fatalf("ExportedOnly dropped %d functions, want 1", len(spec)-len(ExportedOnly(spec, exports)))
	}
}

// Golden direction 2: an export with no spec entry. The same edit shows it:
// "burx" is exported and the spec never mentions it.
func TestDiffSpecExportsExportWithoutSpecEntry(t *testing.T) {
	w := renameExport(t, fixture(t, "token_full_sep.wasm"), "burn", "burx")
	exports, err := ReadExports(w, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	d := DiffSpecExports(specFns(t, w), exports)
	if !reflect.DeepEqual(d.ExportedNotInSpec, []string{"burx"}) {
		t.Fatalf("ExportedNotInSpec = %v, want [burx]", d.ExportedNotInSpec)
	}
}

func TestDiffSpecExportsCleanContract(t *testing.T) {
	w := fixture(t, "token_full_sep.wasm")
	exports, err := ReadExports(w, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	d := DiffSpecExports(specFns(t, w), exports)
	if len(d.SpecNotExported) != 0 || len(d.ExportedNotInSpec) != 0 {
		t.Fatalf("a freshly built fixture should have no differences, got %+v", d)
	}
}

func specFns(t testing.TB, w []byte) []FnSig {
	t.Helper()
	secs, err := ReadCustomSections(w, []string{SectionSpec}, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	entries, err := DecodeSpec(secs[SectionSpec], DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	return Functions(entries)
}

func TestReadExportsRejectsHostileInput(t *testing.T) {
	base := append([]byte(nil), wasmHeader...)
	cases := []struct {
		name string
		wasm []byte
		want error
	}{
		{"not wasm", []byte("nope"), ErrNotWasm},
		{"declared count larger than the bytes", append(append([]byte(nil), base...), 7, 2, 0x7f, 0x00), ErrTruncated},
		{"name length past the section", append(append([]byte(nil), base...), 7, 4, 1, 0x7f, 'a', 0), ErrTruncated},
		{"trailing bytes after the last export", append(append([]byte(nil), base...), 7, 7, 1, 1, 'a', 0, 0, 0xAA, 0xBB), ErrMalformed},
		{"name is not UTF-8", append(append([]byte(nil), base...), 7, 6, 1, 1, 0xff, 0, 0, 0), ErrMalformed},
		{"two export sections", append(append([]byte(nil), base...), 7, 1, 0, 7, 1, 0), ErrMalformed},
		{"over-long LEB128 count", append(append([]byte(nil), base...), 7, 6, 0xff, 0xff, 0xff, 0xff, 0xff, 0x00), ErrMalformed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ReadExports(tc.wasm, DefaultLimits())
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestReadExportsEnforcesLimits(t *testing.T) {
	w := fixture(t, "token_full_sep.wasm")
	_, off := exportSection(t, w)
	if _, err := ReadExports(w, Limits{MaxWasmBytes: 10}); !errors.Is(err, ErrLimit) {
		t.Errorf("MaxWasmBytes: err = %v, want ErrLimit", err)
	}
	if _, err := ReadExports(w, Limits{MaxSectionBytes: off - 1}); !errors.Is(err, ErrLimit) {
		t.Errorf("MaxSectionBytes: err = %v, want ErrLimit", err)
	}
	if _, err := ReadExports(w, Limits{MaxSections: 1}); !errors.Is(err, ErrLimit) {
		t.Errorf("MaxSections: err = %v, want ErrLimit", err)
	}
	if _, err := ReadExports(w, Limits{MaxTypeEntries: 2}); !errors.Is(err, ErrLimit) {
		t.Errorf("MaxTypeEntries: err = %v, want ErrLimit", err)
	}
}

func TestReadExportsNoExportSection(t *testing.T) {
	got, err := ReadExports(wasmHeader, DefaultLimits())
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
}

// FuzzReadExports checks that no input panics or allocates without bound, that
// every failure is one of the package's sentinels, and that the result agrees
// with the reader that already guards the same section walk.
func FuzzReadExports(f *testing.F) {
	seedFixtures(f, func(w []byte) []byte { return w })
	f.Add(append(append([]byte(nil), wasmHeader...), 7, 5, 1, 1, 'a', 0, 0))
	f.Add(append(append([]byte(nil), wasmHeader...), 7, 2, 0x7f, 0))
	f.Fuzz(func(t *testing.T, w []byte) {
		lim := Limits{MaxWasmBytes: 1 << 16, MaxSectionBytes: 1 << 12, MaxSections: 64, MaxTypeEntries: 256}
		names, err := ReadExports(w, lim)
		if err != nil {
			if !isClassified(err) {
				t.Fatalf("unclassified error %v", err)
			}
			return
		}
		if len(names) > lim.MaxTypeEntries {
			t.Fatalf("%d exports exceed the limit", len(names))
		}
		// The section walk must agree with the custom-section reader on
		// whether the module is structurally readable at all.
		if _, err := ReadCustomSections(w, nil, lim); err != nil {
			t.Fatalf("exports read but the section walk failed: %v", err)
		}
	})
}
