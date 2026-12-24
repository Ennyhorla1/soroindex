// Package match checks a contract's function signatures against a SEP's
// rule file. It produces the "inferred" tier: what the interface matches,
// which is evidence about shape only, never a claim and never proof of
// behavior (CLAUDE.md §5.6, §5.7).
package match

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"sort"
	"strings"
)

// ErrInvalidRules means a rule file failed validation.
var ErrInvalidRules = errors.New("invalid rule file")

// RuleFile is one SEP's interface rules (rules/sep-NNNN.json).
type RuleFile struct {
	SEP              int                `json:"sep"`
	RulesetVersion   string             `json:"ruleset_version"`
	Source           string             `json:"source"`
	Required         []FnRule           `json:"required"`
	Optional         []FnRule           `json:"optional"`
	Types            map[string]UDTRule `json:"types,omitempty"`
	Events           []EventRule        `json:"events,omitempty"`
	PartialThreshold *float64           `json:"partial_threshold,omitempty"`
	Requires         []int              `json:"requires,omitempty"`
}

// UDTRule is the structure a SEP gives one of its user-defined types: struct
// field types or union case types in order.
type UDTRule struct {
	Kind   string     `json:"kind"`
	Fields [][]string `json:"fields,omitempty"`
	Cases  [][]string `json:"cases,omitempty"`
}

// EventRule is one event a SEP specifies, by name and topic and data types.
//
// DataFormat, when set, is the layout the SEP gives the event's data:
// "single-value", "vec" or "map", as the contractspecv0 event entry records
// it. A reader decodes the data by that layout, so the same types in another
// layout are a different interface: a map read as a vec has no keys. An
// empty DataFormat leaves the layout unchecked, for SEPs that do not say.
type EventRule struct {
	Name       string     `json:"name"`
	Topics     [][]string `json:"topics"`
	Data       [][]string `json:"data"`
	DataFormat string     `json:"data_format,omitempty"`
}

// eventDataFormats are the layouts sepmeta.EventSig.Format reports.
var eventDataFormats = map[string]bool{"single-value": true, "vec": true, "map": true}

// FnRule is one function a SEP specifies: the types accepted at each input
// position and the output type.
type FnRule struct {
	Fn     string     `json:"fn"`
	Inputs [][]string `json:"inputs"`
	Output []string   `json:"output"`
}

// These mirror rules/schema.json, which every rule file is validated
// against twice: by TestRuleFilesMatchSchema with internal/jsonschema in go
// test, and by check-jsonschema in CI's lint job. Keep the two in step.
var (
	fnNameRe   = regexp.MustCompile(`^[A-Za-z0-9_]{1,32}$`)
	typeRe     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_:<>,()]*$`)
	rulesetRe  = regexp.MustCompile(`^sep[0-9]{1,6}-v[0-9]+\.[0-9]+\.[0-9]+(-r[0-9]+)?$`)
	ruleFileRe = regexp.MustCompile(`^sep-[0-9]{4,6}\.json$`)
)

// ParseRuleFile decodes and validates one rule file. Unknown fields are
// rejected so a typo cannot silently drop a rule.
func ParseRuleFile(b []byte) (RuleFile, error) {
	var r RuleFile
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return RuleFile{}, fmt.Errorf("%w: %w", ErrInvalidRules, err)
	}
	if dec.More() {
		return RuleFile{}, fmt.Errorf("%w: trailing data", ErrInvalidRules)
	}
	if err := r.validate(); err != nil {
		return RuleFile{}, fmt.Errorf("%w: sep %d: %w", ErrInvalidRules, r.SEP, err)
	}
	return r, nil
}

// FieldError is a validation failure that knows where in the rule file it
// is. Its message is the one validate always gave, so error text is the same
// whether or not a caller asks for the location; CheckRuleFile uses Path to
// point at the line.
type FieldError struct {
	// Path is a JSON path such as required[3].inputs[1], "" for the file.
	Path string
	Err  error
}

func (e *FieldError) Error() string { return e.Err.Error() }
func (e *FieldError) Unwrap() error { return e.Err }

// at wraps err with the path of the field it is about.
func at(path string, format string, args ...any) error {
	return &FieldError{Path: path, Err: fmt.Errorf(format, args...)}
}

// validTypeList checks one position's list of accepted types.
func validTypeList(path string, alts []string, describe func(t string) string, empty string) error {
	if len(alts) == 0 {
		return at(path, "%s", empty)
	}
	dup := map[string]bool{}
	for _, t := range alts {
		if !typeRe.MatchString(t) || dup[t] {
			return at(path, "%s", describe(t))
		}
		dup[t] = true
	}
	return nil
}

func (r RuleFile) validate() error {
	switch {
	case r.SEP < 1 || r.SEP > 999999:
		return at("sep", "sep %d out of range", r.SEP)
	case !rulesetRe.MatchString(r.RulesetVersion):
		return at("ruleset_version", "ruleset_version %q does not match %s", r.RulesetVersion, rulesetRe)
	case len(r.Source) < 20:
		return at("source", "source must say where the rules came from")
	case len(r.Required) == 0:
		return at("required", "required is empty")
	case r.Optional == nil:
		return at("", "optional must be present (use [])")
	}
	if err := r.validateRequires(); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, list := range []struct {
		name  string
		rules []FnRule
	}{{"required", r.Required}, {"optional", r.Optional}} {
		for i, f := range list.rules {
			base := fmt.Sprintf("%s[%d]", list.name, i)
			if !fnNameRe.MatchString(f.Fn) {
				return at(base+".fn", "function name %q invalid", f.Fn)
			}
			if seen[f.Fn] {
				return at(base+".fn", "function %q listed twice", f.Fn)
			}
			seen[f.Fn] = true
			if f.Inputs == nil || f.Output == nil {
				return at(base, "%s: inputs and output must be present", f.Fn)
			}
			if len(f.Output) > 1 {
				return at(base+".output", "%s: at most one output type", f.Fn)
			}
			for j, alts := range f.Inputs {
				fn := f.Fn
				j := j
				if err := validTypeList(fmt.Sprintf("%s.inputs[%d]", base, j), alts,
					func(t string) string { return fmt.Sprintf("%s: input %d type %q invalid or repeated", fn, j, t) },
					fmt.Sprintf("%s: input %d accepts no type", fn, j)); err != nil {
					return err
				}
			}
			for k, t := range f.Output {
				if !typeRe.MatchString(t) {
					return at(fmt.Sprintf("%s.output[%d]", base, k), "%s: output type %q invalid", f.Fn, t)
				}
			}
		}
	}
	names := make([]string, 0, len(r.Types))
	for name := range r.Types {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		udt := r.Types[name]
		base := "types." + name
		if !fnNameRe.MatchString(name) {
			return at(base, "type name %q invalid", name)
		}
		switch udt.Kind {
		case "struct":
			for i, alts := range udt.Fields {
				i := i
				if err := validTypeList(fmt.Sprintf("%s.fields[%d]", base, i), alts,
					func(t string) string { return fmt.Sprintf("%s: field %d type %q invalid or repeated", name, i, t) },
					fmt.Sprintf("%s: field %d accepts no type", name, i)); err != nil {
					return err
				}
			}
		case "union":
			for i, alts := range udt.Cases {
				// A union case may carry no type at all.
				dup := map[string]bool{}
				for _, t := range alts {
					if !typeRe.MatchString(t) || dup[t] {
						return at(fmt.Sprintf("%s.cases[%d]", base, i), "%s: case %d type %q invalid or repeated", name, i, t)
					}
					dup[t] = true
				}
			}
		case "enum", "error_enum":
		default:
			return at(base+".kind", "type %s: unknown kind %q", name, udt.Kind)
		}
	}
	seenEvents := map[string]bool{}
	for i, ev := range r.Events {
		base := fmt.Sprintf("events[%d]", i)
		if !fnNameRe.MatchString(ev.Name) {
			return at(base+".name", "event name %q invalid", ev.Name)
		}
		if seenEvents[ev.Name] {
			return at(base+".name", "event %q listed twice", ev.Name)
		}
		seenEvents[ev.Name] = true
		if ev.Topics == nil || ev.Data == nil {
			return at(base, "event %s: topics and data must be present", ev.Name)
		}
		if ev.DataFormat != "" && !eventDataFormats[ev.DataFormat] {
			return at(base+".data_format", "event %s: data_format %q is not single-value, vec or map", ev.Name, ev.DataFormat)
		}
		if ev.DataFormat == "single-value" && len(ev.Data) != 1 {
			return at(base+".data_format", "event %s: single-value data_format needs exactly one data entry", ev.Name)
		}
		for j, alts := range ev.Topics {
			name, j := ev.Name, j
			if err := validTypeList(fmt.Sprintf("%s.topics[%d]", base, j), alts,
				func(t string) string {
					return fmt.Sprintf("event %s: topic %d type %q invalid or repeated", name, j, t)
				},
				fmt.Sprintf("event %s: topic %d accepts no type", name, j)); err != nil {
				return err
			}
		}
		for j, alts := range ev.Data {
			name, j := ev.Name, j
			if err := validTypeList(fmt.Sprintf("%s.data[%d]", base, j), alts,
				func(t string) string { return fmt.Sprintf("event %s: data %d type %q invalid or repeated", name, j, t) },
				fmt.Sprintf("event %s: data %d accepts no type", name, j)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r RuleFile) validateRequires() error {
	if r.Requires == nil {
		return nil
	}
	seen := map[int]bool{}
	for i, sep := range r.Requires {
		if sep < 1 || sep > 999999 {
			return at(fmt.Sprintf("requires[%d]", i), "requires sep %d out of range", sep)
		}
		if seen[sep] {
			return at(fmt.Sprintf("requires[%d]", i), "requires sep %d listed twice", sep)
		}
		seen[sep] = true
	}
	return nil
}

// LoadRules reads every sep-NNNN.json in fsys, validates each, and returns
// them sorted by SEP. Two files for the same SEP are an error. Cycles in the
// requires graph (A requires B, B requires A) are rejected at load time.
func LoadRules(fsys fs.FS) ([]RuleFile, error) {
	names, err := fs.Glob(fsys, "sep-*.json")
	if err != nil {
		return nil, err
	}
	var out []RuleFile
	bySEP := map[int]string{}
	for _, n := range names {
		if !ruleFileRe.MatchString(path.Base(n)) {
			return nil, fmt.Errorf("%w: unexpected file name %q", ErrInvalidRules, n)
		}
		b, err := fs.ReadFile(fsys, n)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", n, err)
		}
		r, err := ParseRuleFile(b)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", n, err)
		}
		if want := fmt.Sprintf("sep-%04d.json", r.SEP); path.Base(n) != want {
			return nil, fmt.Errorf("%w: %s holds sep %d; name it %s", ErrInvalidRules, n, r.SEP, want)
		}
		if prev, dup := bySEP[r.SEP]; dup {
			return nil, fmt.Errorf("%w: sep %d in both %s and %s", ErrInvalidRules, r.SEP, prev, n)
		}
		bySEP[r.SEP] = n
		out = append(out, r)
	}
	if err := checkRequiresCycles(out); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SEP < out[j].SEP })
	return out, nil
}

// checkRequiresCycles detects cycles in the requires graph using DFS.
// It returns an error describing the cycle if one exists.
func checkRequiresCycles(rules []RuleFile) error {
	// Build adjacency list: sep -> list of required seps
	seps := map[int]RuleFile{}
	for _, r := range rules {
		seps[r.SEP] = r
	}
	// 0 = unvisited, 1 = in progress, 2 = done
	state := map[int]int{}
	var dfs func(sep int, path []int) error
	dfs = func(sep int, path []int) error {
		if state[sep] == 2 {
			return nil // already fully processed
		}
		if state[sep] == 1 {
			// found a cycle - find where it starts in the path
			cycleStart := -1
			for i, s := range path {
				if s == sep {
					cycleStart = i
					break
				}
			}
			if cycleStart >= 0 {
				cycle := append(path[cycleStart:], sep)
				return fmt.Errorf("requires cycle: %s -> %s",
					strings.Join(mapSep(cycle[:len(cycle)-1], seps), " -> "),
					strings.Join(mapSep(cycle[1:], seps), " -> "))
			}
			return fmt.Errorf("requires cycle involving %d", sep)
		}
		state[sep] = 1
		path = append(path, sep)
		r, hasRule := seps[sep]
		if hasRule {
			for _, required := range r.Requires {
				if err := dfs(required, path); err != nil {
					return err
				}
			}
		}
		state[sep] = 2
		return nil
	}
	for _, r := range rules {
		if state[r.SEP] == 0 {
			if err := dfs(r.SEP, []int{}); err != nil {
				return err
			}
		}
	}
	return nil
}

// mapSep returns the source name for a sep, or "sep-NNN" if not found.
func mapSep(s []int, seps map[int]RuleFile) []string {
	out := make([]string, len(s))
	for i, s := range s {
		if r, ok := seps[s]; ok {
			out[i] = fmt.Sprintf("sep-%d", r.SEP)
		} else {
			out[i] = fmt.Sprintf("sep-%d", s)
		}
	}
	return out
}
