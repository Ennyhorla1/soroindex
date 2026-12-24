// Package sepmeta reads the SEP-47 declarations and the interface spec that
// a Soroban contract embeds in its Wasm custom sections.
//
// A contract states which SEPs it implements in a "sep" entry of its
// contractmetav0 section (SEP-47), and describes its functions and events in
// its contractspecv0 section. This package turns them into plain Go values:
//
//	secs, err := sepmeta.ReadCustomSections(wasm,
//		[]string{sepmeta.SectionMeta, sepmeta.SectionSpec}, sepmeta.DefaultLimits())
//	entries, err := sepmeta.DecodeMeta(secs[sepmeta.SectionMeta], sepmeta.DefaultLimits())
//	claims := sepmeta.ParseSEP47(entries, sepmeta.Lenient)  // claims.SEPs == [41]
//	spec, err := sepmeta.DecodeSpec(secs[sepmeta.SectionSpec], sepmeta.DefaultLimits())
//	fns := sepmeta.Functions(spec)                          // name + type names
//	events := sepmeta.Events(spec)                          // topic and data layouts
//
// For a module on disk, [ReadCustomSectionsAt] reads the same sections from
// an io.ReaderAt, touching only section headers and the requested payloads,
// so memory scales with those payloads rather than with the module.
//
// Events reports only what the spec declares: event name, prefix topics,
// parameter names and types, whether each parameter is a topic or data, and
// the declared data format. It does not read emitted events or check that the
// contract actually emits them. A declaration is what the contract says, not
// what it does. SEP-47 leaves claims unverified, and so does this package:
// compare Functions against the SEP's interface to check the claim, and
// remember that even a matching interface says nothing about behavior.
//
// # Untrusted input
//
// Every input to this package is treated as hostile: Wasm bytes and XDR come
// from the network and may be crafted. Each length read from them is checked
// against the bytes remaining and against a configured [Limits] before any
// allocation, and malformed input is returned as an error, never a panic.
// Errors match one of [ErrNotWasm], [ErrTruncated], [ErrMalformed] or
// [ErrLimit] under errors.Is. The package only parses bytes; it never
// executes Wasm.
//
// # Versioning
//
// [ParserVersion] changes whenever the output for some input changes, so
// stored results can be traced to the rules that produced them.
package sepmeta
