package apiref

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// parseYAML decodes the subset of YAML that docs/openapi.yaml is written in:
// block mappings and sequences, plain and quoted scalars, single-line flow
// sequences ([a, b]), literal block scalars (| and |-) and comments. It
// returns *yamlMap (a mapping that keeps its keys in document order, so the
// reference lists paths and fields as the spec writes them), []any,
// string, bool, json.Number and nil.
//
// The module takes no YAML dependency (CONTRIBUTING.md), so anything
// outside the subset is an error naming the line: anchors and aliases,
// tags, flow mappings, folded scalars, multi-line plain scalars, several
// documents, and tab indentation. A spec edit that needs one of those
// fails the generator instead of being misread.
func parseYAML(src []byte) (any, error) {
	p := &yamlParser{}
	for i, raw := range strings.Split(strings.ReplaceAll(string(src), "\r\n", "\n"), "\n") {
		p.lines = append(p.lines, yamlLine{num: i + 1, raw: raw})
	}
	for _, l := range p.lines {
		body := strings.TrimLeft(l.raw, " ")
		if strings.HasPrefix(body, "\t") || strings.HasPrefix(l.raw, "\t") {
			return nil, l.errorf("tab indentation is not supported")
		}
		if l.raw == "---" || l.raw == "..." {
			return nil, l.errorf("document markers are not supported")
		}
	}
	first, ok := p.peek()
	if !ok {
		return nil, fmt.Errorf("yaml: empty document")
	}
	v, err := p.node(first.indent())
	if err != nil {
		return nil, err
	}
	if l, ok := p.peek(); ok {
		return nil, l.errorf("unexpected content at indentation %d", l.indent())
	}
	return v, nil
}

type yamlLine struct {
	num int
	raw string
}

func (l yamlLine) indent() int { return len(l.raw) - len(strings.TrimLeft(l.raw, " ")) }

// content is the line without indentation or a trailing comment.
func (l yamlLine) content() string { return stripComment(strings.TrimLeft(l.raw, " ")) }

func (l yamlLine) errorf(format string, args ...any) error {
	return fmt.Errorf("yaml line %d: %s", l.num, fmt.Sprintf(format, args...))
}

type yamlParser struct {
	lines []yamlLine
	pos   int
}

// peek returns the next line with content, skipping blank and comment lines.
func (p *yamlParser) peek() (yamlLine, bool) {
	for p.pos < len(p.lines) {
		l := p.lines[p.pos]
		if l.content() != "" {
			return l, true
		}
		p.pos++
	}
	return yamlLine{}, false
}

// node parses the block starting at the next line, which must be indented
// exactly ind.
func (p *yamlParser) node(ind int) (any, error) {
	l, ok := p.peek()
	if !ok || l.indent() < ind {
		return nil, nil
	}
	if l.indent() > ind {
		return nil, l.errorf("unexpected indentation %d, want %d", l.indent(), ind)
	}
	if isSeqItem(l.content()) {
		return p.sequence(ind)
	}
	return p.mapping(ind)
}

func isSeqItem(c string) bool { return c == "-" || strings.HasPrefix(c, "- ") }

// yamlMap is a mapping in document order.
type yamlMap struct {
	keys []string
	vals map[string]any
}

func (m *yamlMap) get(k string) any {
	if m == nil {
		return nil
	}
	return m.vals[k]
}

// MarshalJSON writes the mapping as a JSON object in document order.
func (m *yamlMap) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	b.WriteByte('{')
	for i, k := range m.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kj, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		vj, err := json.Marshal(m.vals[k])
		if err != nil {
			return nil, err
		}
		b.Write(kj)
		b.WriteByte(':')
		b.Write(vj)
	}
	b.WriteByte('}')
	return []byte(b.String()), nil
}

func (p *yamlParser) mapping(ind int) (*yamlMap, error) {
	m := &yamlMap{vals: map[string]any{}}
	for {
		l, ok := p.peek()
		if !ok || l.indent() < ind {
			return m, nil
		}
		if l.indent() > ind {
			return nil, l.errorf("unexpected indentation %d, want %d (multi-line plain scalars are not supported)", l.indent(), ind)
		}
		c := l.content()
		if isSeqItem(c) {
			return nil, l.errorf("sequence item where a mapping key was expected")
		}
		key, rest, err := splitKey(c)
		if err != nil {
			return nil, l.errorf("%v", err)
		}
		if _, dup := m.vals[key]; dup {
			return nil, l.errorf("duplicate key %q", key)
		}
		p.pos++
		v, err := p.value(l, ind, rest)
		if err != nil {
			return nil, err
		}
		m.keys = append(m.keys, key)
		m.vals[key] = v
	}
}

// value parses what follows "key:" on line l, whose mapping is at ind.
func (p *yamlParser) value(l yamlLine, ind int, rest string) (any, error) {
	switch rest {
	case "":
		next, ok := p.peek()
		if !ok || next.indent() < ind {
			return nil, nil
		}
		// A sequence may sit at its key's own indentation.
		if next.indent() == ind && isSeqItem(next.content()) {
			return p.sequence(ind)
		}
		if next.indent() == ind {
			return nil, nil
		}
		return p.node(next.indent())
	case "|", "|-":
		return p.literal(ind, rest == "|-"), nil
	}
	if strings.HasPrefix(rest, "|") || strings.HasPrefix(rest, ">") {
		return nil, l.errorf("block scalar %q is not supported; use | or |-", rest)
	}
	return scalarOrFlow(l, rest)
}

func (p *yamlParser) sequence(ind int) ([]any, error) {
	var out []any
	for {
		l, ok := p.peek()
		if !ok || l.indent() < ind {
			return out, nil
		}
		c := l.content()
		if l.indent() > ind || !isSeqItem(c) {
			if l.indent() == ind {
				return out, nil // a sibling key of the mapping that holds this sequence
			}
			return nil, l.errorf("unexpected indentation %d inside a sequence at %d", l.indent(), ind)
		}
		item := strings.TrimPrefix(strings.TrimPrefix(c, "-"), " ")
		if item == "" {
			p.pos++
			next, ok := p.peek()
			if !ok || next.indent() <= ind {
				out = append(out, nil)
				continue
			}
			v, err := p.node(next.indent())
			if err != nil {
				return nil, err
			}
			out = append(out, v)
			continue
		}
		if _, _, err := splitKey(item); err == nil && !strings.HasPrefix(item, "[") && !strings.HasPrefix(item, `"`) && !strings.HasPrefix(item, "'") {
			// "- key: value" opens a mapping whose keys align with "key".
			// Rewrite the dash as indentation and parse it as that mapping.
			itemInd := ind + (len(c) - len(item))
			p.lines[p.pos].raw = strings.Repeat(" ", itemInd) + strings.TrimLeft(l.raw, " ")[len(c)-len(item):]
			v, err := p.mapping(itemInd)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
			continue
		}
		p.pos++
		v, err := scalarOrFlow(l, item)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
}

// literal reads a | block scalar: the following lines indented deeper than
// the key, with that common indentation removed. Clip keeps one final
// newline; strip (|-) keeps none.
func (p *yamlParser) literal(keyInd int, strip bool) string {
	var lines []string
	blockInd := -1
	for p.pos < len(p.lines) {
		l := p.lines[p.pos]
		if strings.TrimSpace(l.raw) == "" {
			lines = append(lines, "")
			p.pos++
			continue
		}
		if l.indent() <= keyInd {
			break
		}
		if blockInd < 0 {
			blockInd = l.indent()
		}
		if l.indent() < blockInd {
			break
		}
		lines = append(lines, l.raw[blockInd:])
		p.pos++
	}
	text := strings.TrimRight(strings.Join(lines, "\n"), "\n")
	if strip || text == "" {
		return text
	}
	return text + "\n"
}

// splitKey splits "key: rest" or "key:". Keys are plain or double-quoted.
func splitKey(c string) (key, rest string, err error) {
	if strings.HasPrefix(c, `"`) {
		end := closingQuote(c)
		if end < 0 {
			return "", "", fmt.Errorf("unterminated quoted key")
		}
		k, err := strconv.Unquote(c[:end+1])
		if err != nil {
			return "", "", fmt.Errorf("quoted key: %v", err)
		}
		after := c[end+1:]
		if after != ":" && !strings.HasPrefix(after, ": ") {
			return "", "", fmt.Errorf("expected ':' after quoted key")
		}
		return k, strings.TrimSpace(strings.TrimPrefix(after, ":")), nil
	}
	if i := strings.Index(c, ": "); i > 0 {
		return checkPlainKey(c[:i], strings.TrimSpace(c[i+2:]))
	}
	if strings.HasSuffix(c, ":") && len(c) > 1 {
		return checkPlainKey(c[:len(c)-1], "")
	}
	return "", "", fmt.Errorf("expected 'key: value', got %q", c)
}

func checkPlainKey(k, rest string) (string, string, error) {
	if strings.ContainsAny(k[:1], "[{&*!|>'\"%@`") {
		return "", "", fmt.Errorf("unsupported key %q", k)
	}
	return k, rest, nil
}

// closingQuote returns the index of the quote ending the double-quoted
// string that starts s, or -1.
func closingQuote(s string) int {
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return -1
}

// stripComment removes a trailing comment: '#' at the start or after a
// space, outside quotes.
func stripComment(s string) string {
	inDouble, inSingle := false, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && inDouble:
			i++
		case c == '"' && !inSingle:
			inDouble = !inDouble
		case c == '\'' && !inDouble:
			inSingle = !inSingle
		case c == '#' && !inDouble && !inSingle && (i == 0 || s[i-1] == ' '):
			return strings.TrimRight(s[:i], " ")
		}
	}
	return strings.TrimRight(s, " ")
}

func scalarOrFlow(l yamlLine, s string) (any, error) {
	switch {
	case strings.HasPrefix(s, "["):
		if !strings.HasSuffix(s, "]") {
			return nil, l.errorf("flow sequences must close on the same line")
		}
		inner := strings.TrimSpace(s[1 : len(s)-1])
		out := []any{}
		if inner == "" {
			return out, nil
		}
		for _, part := range splitFlow(inner) {
			v, err := scalar(l, strings.TrimSpace(part))
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case strings.HasPrefix(s, "{"):
		return nil, l.errorf("flow mappings are not supported")
	}
	return scalar(l, s)
}

// splitFlow splits a flow sequence's items on commas outside quotes.
func splitFlow(s string) []string {
	var parts []string
	start, inDouble, inSingle := 0, false, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\' && inDouble:
			i++
		case c == '"' && !inSingle:
			inDouble = !inDouble
		case c == '\'' && !inDouble:
			inSingle = !inSingle
		case c == ',' && !inDouble && !inSingle:
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	return append(parts, s[start:])
}

var (
	yamlInt   = regexp.MustCompile(`^[-+]?[0-9]+$`)
	yamlFloat = regexp.MustCompile(`^[-+]?([0-9]+\.[0-9]*|\.[0-9]+)([eE][-+]?[0-9]+)?$`)
)

func scalar(l yamlLine, s string) (any, error) {
	switch {
	case s == "":
		return nil, nil
	case strings.HasPrefix(s, `"`):
		end := closingQuote(s)
		if end != len(s)-1 {
			return nil, l.errorf("malformed double-quoted scalar %s", s)
		}
		v, err := strconv.Unquote(s)
		if err != nil {
			return nil, l.errorf("double-quoted scalar %s: %v", s, err)
		}
		return v, nil
	case strings.HasPrefix(s, "'"):
		if len(s) < 2 || !strings.HasSuffix(s, "'") {
			return nil, l.errorf("malformed single-quoted scalar %s", s)
		}
		inner := s[1 : len(s)-1]
		if strings.Count(strings.ReplaceAll(inner, "''", ""), "'") > 0 {
			return nil, l.errorf("malformed single-quoted scalar %s", s)
		}
		return strings.ReplaceAll(inner, "''", "'"), nil
	case strings.ContainsAny(s[:1], "&*!{|>%@`"):
		return nil, l.errorf("unsupported YAML construct %q (anchors, aliases, tags and flow mappings are not supported)", s)
	case strings.Contains(s, ": "):
		return nil, l.errorf("plain scalar %q contains ': '; quote it", s)
	}
	switch s {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "null", "~":
		return nil, nil
	}
	if yamlInt.MatchString(s) || yamlFloat.MatchString(s) {
		return json.Number(strings.TrimPrefix(s, "+")), nil
	}
	return s, nil
}
