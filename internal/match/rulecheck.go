package match

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Problem is one defect of a rule file, with where it is. Path is the JSON
// path of the field (required[3].inputs[1]); Line and Column, both counted
// from 1, locate it in the bytes that were checked.
type Problem struct {
	Path    string `json:"path"`
	Line    int    `json:"line"`
	Column  int    `json:"column"`
	Message string `json:"message"`
}

// CheckRuleFile decodes and validates b exactly as ParseRuleFile does, and
// says where the first defect is. A nil Problem means the file is valid and
// the RuleFile is usable; ParseRuleFile would return the same verdict.
// Callers that only need pass or fail should keep using ParseRuleFile.
func CheckRuleFile(b []byte) (RuleFile, *Problem) {
	var r RuleFile
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return RuleFile{}, decodeProblem(b, err)
	}
	if dec.More() {
		off := int(dec.InputOffset())
		line, col := lineColumn(b, skipSeparators(b, off))
		return RuleFile{}, &Problem{Line: line, Column: col, Message: "trailing data after the rule file"}
	}
	if err := r.validate(); err != nil {
		p := &Problem{Message: err.Error()}
		var fe *FieldError
		if errors.As(err, &fe) {
			p.Path = fe.Path
		}
		line, col := lineColumn(b, locatePath(b, p.Path))
		p.Line, p.Column = line, col
		return RuleFile{}, p
	}
	return r, nil
}

// Locate returns the 1-based line and column of the value at a JSON path such
// as required[3].inputs[1] in b. A path that is not in the file gives the
// nearest container that is.
func Locate(b []byte, path string) (line, column int) {
	return lineColumn(b, locatePath(b, path))
}

// CheckSet reports a requires cycle among files, as LoadRules does once it
// has read every file.
func CheckSet(files []RuleFile) error { return checkRequiresCycles(files) }

// decodeProblem turns a JSON error into a located Problem.
func decodeProblem(b []byte, err error) *Problem {
	var syn *json.SyntaxError
	var typ *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syn):
		line, col := lineColumn(b, int(syn.Offset)-1)
		return &Problem{Line: line, Column: col, Message: "invalid JSON: " + syn.Error()}
	case errors.As(err, &typ):
		line, col := lineColumn(b, int(typ.Offset)-1)
		return &Problem{Path: typ.Field, Line: line, Column: col,
			Message: fmt.Sprintf("%s must be %s, not %s", typ.Field, typ.Type, typ.Value)}
	case strings.HasPrefix(err.Error(), "json: unknown field "):
		// DisallowUnknownFields names the key but not where it is.
		key := strings.TrimPrefix(err.Error(), "json: unknown field ")
		off := bytes.Index(b, []byte(key))
		line, col := lineColumn(b, off)
		return &Problem{Path: strings.Trim(key, `"`), Line: line, Column: col, Message: "unknown field " + key + "; a misspelled rule is not silently dropped"}
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		line, col := lineColumn(b, len(b))
		return &Problem{Line: line, Column: col, Message: "invalid JSON: unexpected end of file"}
	}
	return &Problem{Line: 1, Column: 1, Message: err.Error()}
}

// lineColumn converts a byte offset to a 1-based line and column. An offset
// outside b, or negative, reads as the start of the file.
func lineColumn(b []byte, off int) (line, col int) {
	if off < 0 || off > len(b) {
		return 1, 1
	}
	line = 1 + bytes.Count(b[:off], []byte{'\n'})
	col = off - (bytes.LastIndexByte(b[:off], '\n') + 1) + 1
	return line, col
}

func skipSeparators(b []byte, off int) int {
	for off < len(b) && strings.IndexByte(" \t\r\n,:", b[off]) >= 0 {
		off++
	}
	return off
}

// locatePath returns the offset of the value at a path such as
// required[3].inputs[1]. A path that does not exist in the file, such as a
// field that is missing, gives the nearest container that does.
func locatePath(b []byte, path string) int {
	if path == "" {
		return skipSeparators(b, 0)
	}
	var segs []any
	for _, part := range strings.Split(path, ".") {
		name, rest, _ := strings.Cut(part, "[")
		if name != "" {
			segs = append(segs, name)
		}
		for rest != "" {
			idx, tail, _ := strings.Cut(rest, "]")
			n, err := strconv.Atoi(idx)
			if err != nil {
				return skipSeparators(b, 0)
			}
			segs = append(segs, n)
			rest = strings.TrimPrefix(tail, "[")
		}
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	return findValue(dec, b, segs, skipSeparators(b, 0))
}

// findValue walks the next value of dec down segs. here is the offset of
// that value; it is what is returned when a segment is not found.
func findValue(dec *json.Decoder, b []byte, segs []any, here int) int {
	if len(segs) == 0 {
		return here
	}
	tok, err := dec.Token()
	if err != nil {
		return here
	}
	switch segs[0].(type) {
	case string:
		if tok != json.Delim('{') {
			return here
		}
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				return here
			}
			start := skipSeparators(b, int(dec.InputOffset()))
			if k == segs[0] {
				return findValue(dec, b, segs[1:], start)
			}
			var skip json.RawMessage
			if dec.Decode(&skip) != nil {
				return here
			}
		}
	case int:
		if tok != json.Delim('[') {
			return here
		}
		for i := 0; dec.More(); i++ {
			start := skipSeparators(b, int(dec.InputOffset()))
			if i == segs[0] {
				return findValue(dec, b, segs[1:], start)
			}
			var skip json.RawMessage
			if dec.Decode(&skip) != nil {
				return here
			}
		}
	}
	return here
}
