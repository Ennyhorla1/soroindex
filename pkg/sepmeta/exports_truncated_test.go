package sepmeta

import (
	"errors"
	"testing"
)

// TestReadExportsRejectsAnExportCutShort: an export whose name fits but whose
// kind byte or index is missing is truncated input, an error and never a
// partial list. The declared count passes the size check in both cases, so
// only the per-field reads can catch them.
func TestReadExportsRejectsAnExportCutShort(t *testing.T) {
	section := func(payload ...byte) []byte {
		w := append([]byte(nil), wasmHeader...)
		w = append(w, exportSectionID, byte(len(payload))) // #nosec G115 -- payloads here are a few bytes
		return append(w, payload...)
	}
	for name, w := range map[string][]byte{
		"no kind after the name":  section(1, 2, 'a', 'b'),
		"no index after the kind": section(1, 1, 'a', 0),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ReadExports(w, DefaultLimits())
			if !errors.Is(err, ErrTruncated) || got != nil {
				t.Fatalf("ReadExports = %v, %v; want nil and ErrTruncated", got, err)
			}
		})
	}
}
