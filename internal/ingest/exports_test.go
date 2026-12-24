package ingest

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/match"
	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
)

// renameWasmExport renames one export in the export section only, keeping the
// length so the module stays valid. The spec section holds the same text and
// is not touched, which is exactly the "spec says one thing, module exports
// another" case the cross-check exists for.
func renameWasmExport(t *testing.T, wasm []byte, from, to string) []byte {
	t.Helper()
	out := append([]byte(nil), wasm...)
	i := 8
	for i < len(out) {
		id := out[i]
		i++
		size, n := 0, 0
		for shift := 0; ; shift += 7 {
			b := out[i+n]
			size |= int(b&0x7f) << shift
			n++
			if b&0x80 == 0 {
				break
			}
		}
		i += n
		if id == 7 {
			sec := out[i : i+size]
			j := bytes.Index(sec, append([]byte{byte(len(from))}, from...)) // #nosec G115 -- export names in these fixtures are a few bytes, one LEB128 byte
			if j < 0 {
				t.Fatalf("export %q not found", from)
			}
			copy(sec[j+1:], to)
			return out
		}
		i += size
	}
	t.Fatal("no export section")
	return nil
}

func sep41Status(t *testing.T, r WasmResult) match.Result {
	t.Helper()
	m, ok := r.MatchFor(41)
	if !ok {
		t.Fatal("no SEP-41 result")
	}
	return m
}

func TestAnalyzeCleanContractHasNoExportDifferences(t *testing.T) {
	code, h := wasmFixture(t, "token_full_sep.wasm")
	r := Analyze(h, code, testRuleFiles(t), match.Matcher{PartialThreshold: 0.5}, sepmeta.DefaultLimits())
	if !r.ExportsChecked || len(r.SpecNotExported) != 0 || len(r.ExportedNotInSpec) != 0 {
		t.Fatalf("checked=%v spec-not-exported=%v exported-not-in-spec=%v", r.ExportsChecked, r.SpecNotExported, r.ExportedNotInSpec)
	}
	if got := sep41Status(t, r).Status; got != match.StatusMatch {
		t.Fatalf("status = %s, want match", got)
	}
}

// The spec lists burn, the module no longer exports it: the inferred tier must
// not count it, and both difference lists record the change.
func TestAnalyzeDoesNotCreditAFunctionTheModuleDoesNotExport(t *testing.T) {
	code, h := wasmFixture(t, "token_full_sep.wasm")
	mutated := renameWasmExport(t, code, "burn", "burx")
	r := Analyze(h, mutated, testRuleFiles(t), match.Matcher{PartialThreshold: 0.5}, sepmeta.DefaultLimits())
	if !reflect.DeepEqual(r.SpecNotExported, []string{"burn"}) || !reflect.DeepEqual(r.ExportedNotInSpec, []string{"burx"}) {
		t.Fatalf("spec-not-exported=%v exported-not-in-spec=%v", r.SpecNotExported, r.ExportedNotInSpec)
	}
	m := sep41Status(t, r)
	if m.Status != match.StatusPartial {
		t.Fatalf("status = %s, want partial: burn is advertised but not exported", m.Status)
	}
	found := false
	for _, f := range m.Missing {
		if f == "burn" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing = %v, want burn listed", m.Missing)
	}
	for _, f := range r.Functions {
		if f.Name == "burn" {
			t.Fatal("Functions still lists burn, which the module does not export")
		}
	}
	if r.ParseStatus != ParseOK {
		t.Fatalf("parse status %s: %s", r.ParseStatus, r.ParseError)
	}
}
