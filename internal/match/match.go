package match

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
)

// Status is the outcome of matching one Wasm against one rule file. The
// values are stored and returned by the API; do not rename them.
type Status string

// Statuses (CLAUDE.md §5.7).
const (
	StatusMatch    Status = "match"    // every required function present with accepted types
	StatusPartial  Status = "partial"  // at least PartialThreshold of required functions OK
	StatusMismatch Status = "mismatch" // fewer than PartialThreshold OK
	StatusNoSpec   Status = "no_spec"  // the Wasm has no contractspecv0 section
)

// DefaultPartialThreshold is match.partial_threshold's default.
const DefaultPartialThreshold = 0.5

// Signature is a function's types, as expected by a rule or found in a spec.
type Signature struct {
	Inputs  []string `json:"inputs"`
	Outputs []string `json:"outputs"`
}

// Mismatch is a function present under the right name with the wrong types.
type Mismatch struct {
	Fn       string    `json:"fn"`
	Reason   string    `json:"reason"` // "types" or "duplicate"
	Optional bool      `json:"optional,omitempty"`
	Expected Signature `json:"expected"` // first accepted type at each position
	Actual   Signature `json:"actual"`
}

// Coverage counts how much of a rule file a Wasm implements and how many
// functions it exports beyond it, so a reader can tell a minimal token from
// one with a large extra surface.
type Coverage struct {
	RequiredOK int `json:"required_ok"`
	OptionalOK int `json:"optional_ok"`
	Extra      int `json:"extra"`
}

// EventSignature is an event's topic and data types in order, the part of an
// event spec that defines its interface.
type EventSignature struct {
	Topics []string `json:"topics"`
	Data   []string `json:"data"`
}

// EventMismatch is a rule-file event present in the spec with other types.
type EventMismatch struct {
	Name     string         `json:"name"`
	Reason   string         `json:"reason"`
	Expected EventSignature `json:"expected"`
	Actual   EventSignature `json:"actual"`
}

// EventMatchResult is the outcome of matching a spec's events against a rule
// file's events, reported apart from functions so event coverage never
// changes a function status.
type EventMatchResult struct {
	Status        Status          `json:"status"`
	OKCount       int             `json:"ok_count"`
	RequiredCount int             `json:"required_count"`
	Missing       []string        `json:"missing"`
	Mismatched    []EventMismatch `json:"mismatched"`
}

// Result is the outcome of matching one Wasm against one rule file.
type Result struct {
	SEP                int               `json:"sep"`
	RulesetVersion     string            `json:"ruleset_version"`
	EffectiveThreshold float64           `json:"effective_threshold"`
	Status             Status            `json:"status"`
	OKCount            int               `json:"ok_count"`
	RequiredCount      int               `json:"required_count"`
	Missing            []string          `json:"missing"`
	Mismatched         []Mismatch        `json:"mismatched"`
	MatchedVariants    map[string]string `json:"matched_variants"`
	Extra              []string          `json:"extra"`
	Coverage           Coverage          `json:"coverage"`
	Events             *EventMatchResult `json:"events,omitempty"`
}

// Matcher holds the tunable cutoff between partial and mismatch.
type Matcher struct {
	PartialThreshold float64
	Rulesets         map[int]RuleFile
	TypeTable        sepmeta.TypeTable
}

// Match compares fns with r using the default threshold and no type table,
// which is how the indexer computes the inferred tier.
func Match(fns []sepmeta.FnSig, r RuleFile) Result {
	return Matcher{Rulesets: map[int]RuleFile{}}.Match(fns, r)
}

// WithTypes is Match with a type table, so udt: parameters are compared
// by structure rather than by name alone.
func WithTypes(fns []sepmeta.FnSig, types sepmeta.TypeTable, r RuleFile) Result {
	return Matcher{Rulesets: map[int]RuleFile{}, TypeTable: types}.Match(fns, r)
}

// NoSpec is the result for a Wasm that has no spec section at all.
func NoSpec(r RuleFile) Result {
	threshold := DefaultPartialThreshold
	if r.PartialThreshold != nil {
		threshold = *r.PartialThreshold
	}
	return Result{
		SEP:                r.SEP,
		RulesetVersion:     r.RulesetVersion,
		EffectiveThreshold: threshold,
		Status:             StatusNoSpec,
		RequiredCount:      len(r.Required),
		Missing:            []string{},
		Mismatched:         []Mismatch{},
		MatchedVariants:    map[string]string{},
		Extra:              []string{},
		Coverage:           Coverage{},
	}
}

// WithRules returns m with every loaded rule file available to `requires`.
// Without it a rule file that requires another SEP can never match, because
// the required file counts as not loaded. The command that builds a Matcher
// from the embedded files must call it.
func (m Matcher) WithRules(files []RuleFile) Matcher {
	m.Rulesets = make(map[int]RuleFile, len(files))
	for _, f := range files {
		m.Rulesets[f.SEP] = f
	}
	return m
}

// Match compares types and their order, never parameter names: a spec
// records names, but a SEP's interface is defined by types.
//
// A required function is OK when exactly one function of that name exists
// and each input position holds one of the accepted types, with the
// expected outputs. A name that appears more than once in the spec is
// counted as mismatched, since it is ambiguous which one is called. Extra
// functions not in the rule file are ignored. Optional functions never
// affect the status, but a present optional with wrong types is listed.
//
// If the rule file has a non-empty Requires list, each required SEP whose
// rule file is in the Matcher's Rulesets has its required functions matched
// against the Wasm spec too, and each of them counts toward RequiredCount
// like one of the SEP's own. A required SEP whose rule file is not loaded
// cannot be checked, so it counts as one missing requirement, "sep-N", and
// the contract cannot match. Either way every required function is exactly
// one of ok, missing or mismatched, so OKCount is RequiredCount minus the
// missing and the required mismatched.
func (m Matcher) Match(fns []sepmeta.FnSig, r RuleFile) Result {
	threshold := DefaultPartialThreshold
	if r.PartialThreshold != nil {
		threshold = *r.PartialThreshold
	} else if m.PartialThreshold > 0 {
		threshold = m.PartialThreshold
	}
	byName := map[string][]sepmeta.FnSig{}
	for _, f := range fns {
		byName[f.Name] = append(byName[f.Name], f)
	}
	// Total number of requirements: own required functions, plus every
	// required function of each loaded required SEP, plus one for each
	// required SEP that is not loaded. A nil Rulesets map loads nothing.
	totalRequired := len(r.Required)
	for _, requiredSep := range r.Requires {
		if reqRule, ok := m.Rulesets[requiredSep]; ok {
			totalRequired += len(reqRule.Required)
		} else {
			totalRequired++
		}
	}
	res := Result{
		SEP:                r.SEP,
		RulesetVersion:     r.RulesetVersion,
		EffectiveThreshold: threshold,
		RequiredCount:      totalRequired,
		Missing:            []string{},
		Mismatched:         []Mismatch{},
		MatchedVariants:    map[string]string{},
		Extra:              []string{},
	}

	inRules := map[string]bool{}
	for _, rule := range r.Required {
		inRules[rule.Fn] = true
	}
	for _, rule := range r.Optional {
		inRules[rule.Fn] = true
	}
	for _, requiredSep := range r.Requires {
		if reqRule, ok := m.Rulesets[requiredSep]; ok {
			for _, rule := range reqRule.Required {
				inRules[rule.Fn] = true
			}
			for _, rule := range reqRule.Optional {
				inRules[rule.Fn] = true
			}
		}
	}

	optionalOK := 0
	// check reports whether a function of the given name matches the rule,
	// recording missing/mismatched evidence as side effects.
	check := func(rule FnRule, optional bool) bool {
		got := byName[rule.Fn]
		switch {
		case len(got) == 0:
			if !optional {
				res.Missing = append(res.Missing, rule.Fn)
			}
			return false
		case len(got) > 1:
			res.Mismatched = append(res.Mismatched, m.mismatch(rule, got[0], "duplicate", optional, r))
			return false
		}
		variants, ok := m.fits(rule, got[0], r)
		if !ok {
			res.Mismatched = append(res.Mismatched, m.mismatch(rule, got[0], "types", optional, r))
			return false
		}
		for k, v := range variants {
			res.MatchedVariants[k] = v
		}
		return true
	}

	// Match the SEP's own required functions (as before).
	for _, rule := range r.Required {
		if check(rule, false) {
			res.OKCount++
		}
	}
	// Match optional functions from the rule file (as before).
	for _, rule := range r.Optional {
		if check(rule, true) {
			optionalOK++
		}
	}

	// Match each required SEP's required functions. One whose rule file is
	// not loaded (including when Rulesets is nil) is a single missing
	// requirement, counted in totalRequired above.
	for _, requiredSep := range r.Requires {
		reqRule, ok := m.Rulesets[requiredSep]
		if !ok {
			res.Missing = append(res.Missing, fmt.Sprintf("sep-%d", requiredSep))
			continue
		}
		for _, rule := range reqRule.Required {
			if check(rule, false) {
				res.OKCount++
			}
		}
	}

	seenExtra := map[string]bool{}
	for _, f := range fns {
		if !inRules[f.Name] && !seenExtra[f.Name] {
			res.Extra = append(res.Extra, f.Name)
			seenExtra[f.Name] = true
		}
	}

	res.Coverage = Coverage{
		RequiredOK: res.OKCount,
		OptionalOK: optionalOK,
		Extra:      len(res.Extra),
	}

	sort.Strings(res.Missing)
	sort.Slice(res.Mismatched, func(i, j int) bool { return res.Mismatched[i].Fn < res.Mismatched[j].Fn })

	switch {
	case res.OKCount == res.RequiredCount:
		res.Status = StatusMatch
	case float64(res.OKCount) >= threshold*float64(res.RequiredCount):
		res.Status = StatusPartial
	default:
		res.Status = StatusMismatch
	}
	return res
}

var udtPattern = regexp.MustCompile(`udt:([A-Za-z0-9_]+)`)

func (m Matcher) resolveSpecUDT(name string, visited map[string]bool) string {
	if visited[name] {
		return "cycle:" + name
	}
	visited[name] = true
	defer delete(visited, name)

	if m.TypeTable == nil {
		return "udt:" + name
	}
	def, ok := m.TypeTable[name]
	if !ok {
		return "udt:" + name
	}
	switch def.Kind {
	case sepmeta.UDTKindStruct:
		parts := make([]string, len(def.Fields))
		for i, f := range def.Fields {
			parts[i] = m.expandType(f.Type, visited)
		}
		return "struct(" + strings.Join(parts, ",") + ")"
	case sepmeta.UDTKindUnion:
		parts := make([]string, len(def.Cases))
		for i, c := range def.Cases {
			caseParts := make([]string, len(c.Types))
			for j, t := range c.Types {
				caseParts[j] = m.expandType(t, visited)
			}
			parts[i] = "tuple(" + strings.Join(caseParts, ",") + ")"
		}
		return "union(" + strings.Join(parts, ",") + ")"
	case sepmeta.UDTKindEnum:
		return "enum(" + name + ")"
	case sepmeta.UDTKindErrorEnum:
		return "error_enum(" + name + ")"
	default:
		return "udt:" + name
	}
}

func (m Matcher) expandType(t string, visited map[string]bool) string {
	return udtPattern.ReplaceAllStringFunc(t, func(match string) string {
		name := strings.TrimPrefix(match, "udt:")
		return m.resolveSpecUDT(name, visited)
	})
}

func resolveRuleUDT(name string, r RuleFile, visited map[string]bool) string {
	if visited[name] {
		return "cycle:" + name
	}
	visited[name] = true
	defer delete(visited, name)

	if r.Types == nil {
		return "udt:" + name
	}
	def, ok := r.Types[name]
	if !ok {
		return "udt:" + name
	}
	switch def.Kind {
	case "struct":
		parts := make([]string, len(def.Fields))
		for i, alts := range def.Fields {
			parts[i] = expandRuleType(alts[0], r, visited)
		}
		return "struct(" + strings.Join(parts, ",") + ")"
	case "union":
		parts := make([]string, len(def.Cases))
		for i, alts := range def.Cases {
			caseParts := make([]string, len(alts))
			for j, t := range alts {
				caseParts[j] = expandRuleType(t, r, visited)
			}
			parts[i] = "tuple(" + strings.Join(caseParts, ",") + ")"
		}
		return "union(" + strings.Join(parts, ",") + ")"
	case "enum":
		return "enum(" + name + ")"
	case "error_enum":
		return "error_enum(" + name + ")"
	default:
		return "udt:" + name
	}
}

func expandRuleType(t string, r RuleFile, visited map[string]bool) string {
	return udtPattern.ReplaceAllStringFunc(t, func(match string) string {
		name := strings.TrimPrefix(match, "udt:")
		return resolveRuleUDT(name, r, visited)
	})
}

func (m Matcher) matchType(ruleType string, specType string, r RuleFile) bool {
	ruleExpanded := expandRuleType(ruleType, r, map[string]bool{})
	specExpanded := m.expandType(specType, map[string]bool{})
	if ruleExpanded != ruleType || specExpanded != specType {
		return ruleExpanded == specExpanded
	}
	return ruleType == specType
}

func (m Matcher) fits(rule FnRule, sig sepmeta.FnSig, r RuleFile) (map[string]string, bool) {
	if len(sig.Inputs) != len(rule.Inputs) {
		return nil, false
	}
	if len(sig.Outputs) != len(rule.Output) {
		return nil, false
	}
	for i := range sig.Outputs {
		if !m.matchType(rule.Output[i], sig.Outputs[i], r) {
			return nil, false
		}
	}
	variants := map[string]string{}
	for i, alts := range rule.Inputs {
		found := false
		for _, a := range alts {
			if m.matchType(a, sig.Inputs[i], r) {
				found = true
				break
			}
		}
		if !found {
			return nil, false
		}
		if len(alts) > 1 {
			variants[fmt.Sprintf("%s.inputs[%d]", rule.Fn, i)] = sig.Inputs[i]
		}
	}
	return variants, true
}

func (m Matcher) mismatch(rule FnRule, got sepmeta.FnSig, reason string, optional bool, r RuleFile) Mismatch {
	exp := Signature{Inputs: []string{}, Outputs: []string{}}
	for _, out := range rule.Output {
		expanded := expandRuleType(out, r, map[string]bool{})
		exp.Outputs = append(exp.Outputs, expanded)
	}
	for _, alts := range rule.Inputs {
		expanded := expandRuleType(alts[0], r, map[string]bool{})
		exp.Inputs = append(exp.Inputs, expanded)
	}

	act := Signature{Inputs: []string{}, Outputs: []string{}}
	for _, in := range got.Inputs {
		act.Inputs = append(act.Inputs, m.expandType(in, map[string]bool{}))
	}
	for _, out := range got.Outputs {
		act.Outputs = append(act.Outputs, m.expandType(out, map[string]bool{}))
	}

	return Mismatch{
		Fn: rule.Fn, Reason: reason, Optional: optional, Expected: exp,
		Actual: act,
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// MatchEvents compares a spec's events with r's events. It returns nil when r
// specifies no events, so files without events add nothing to a result.
func (m Matcher) MatchEvents(events []sepmeta.EventSig, r RuleFile) *EventMatchResult {
	if len(r.Events) == 0 {
		return nil
	}
	res := &EventMatchResult{
		RequiredCount: len(r.Events),
		Missing:       []string{},
		Mismatched:    []EventMismatch{},
	}
	byName := map[string][]sepmeta.EventSig{}
	for _, ev := range events {
		matchedKey := ev.Name
		for _, pt := range ev.PrefixTopics {
			for _, rule := range r.Events {
				if strings.EqualFold(pt, rule.Name) {
					matchedKey = rule.Name
					break
				}
			}
		}
		if matchedKey == ev.Name {
			for _, rule := range r.Events {
				if strings.EqualFold(ev.Name, rule.Name) {
					matchedKey = rule.Name
					break
				}
			}
		}
		byName[matchedKey] = append(byName[matchedKey], ev)
	}

	for _, rule := range r.Events {
		got := byName[rule.Name]
		switch {
		case len(got) == 0:
			res.Missing = append(res.Missing, rule.Name)
		case len(got) > 1:
			res.Mismatched = append(res.Mismatched, eventMismatch(rule, got[0], "duplicate"))
		default:
			if reason := eventMisfit(rule, got[0]); reason == "" {
				res.OKCount++
			} else {
				res.Mismatched = append(res.Mismatched, eventMismatch(rule, got[0], reason))
			}
		}
	}

	sort.Strings(res.Missing)
	sort.Slice(res.Mismatched, func(i, j int) bool { return res.Mismatched[i].Name < res.Mismatched[j].Name })

	threshold := m.PartialThreshold
	if threshold <= 0 {
		threshold = DefaultPartialThreshold
	}
	switch {
	case res.OKCount == res.RequiredCount:
		res.Status = StatusMatch
	case float64(res.OKCount) >= threshold*float64(res.RequiredCount):
		res.Status = StatusPartial
	default:
		res.Status = StatusMismatch
	}
	return res
}

// eventMisfit says why sig does not fit rule: "types" when a topic or data
// type differs, "data_format" when every type fits but the data is laid out
// differently from the rule's data_format, and "" when it fits. Types are
// checked first, so "data_format" always means the types were right.
func eventMisfit(rule EventRule, sig sepmeta.EventSig) string {
	if !fitsEventTypes(rule, sig) {
		return "types"
	}
	if rule.DataFormat != "" && sig.Format != rule.DataFormat {
		return "data_format"
	}
	return ""
}

func fitsEventTypes(rule EventRule, sig sepmeta.EventSig) bool {
	if len(sig.Topics) != len(rule.Topics) || len(sig.Data) != len(rule.Data) {
		return false
	}
	for i, alts := range rule.Topics {
		found := false
		for _, a := range alts {
			if sig.Topics[i] == a {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	for i, alts := range rule.Data {
		found := false
		for _, a := range alts {
			if sig.Data[i] == a {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func eventMismatch(rule EventRule, got sepmeta.EventSig, reason string) EventMismatch {
	exp := EventSignature{Topics: []string{}, Data: []string{}}
	for _, alts := range rule.Topics {
		exp.Topics = append(exp.Topics, alts[0])
	}
	for _, alts := range rule.Data {
		exp.Data = append(exp.Data, alts[0])
	}
	return EventMismatch{
		Name:     rule.Name,
		Reason:   reason,
		Expected: exp,
		Actual:   EventSignature{Topics: nonNil(got.Topics), Data: nonNil(got.Data)},
	}
}

// MatchWithEvents is Match plus MatchEvents in one Result.
func (m Matcher) MatchWithEvents(fns []sepmeta.FnSig, events []sepmeta.EventSig, r RuleFile) Result {
	res := m.Match(fns, r)
	res.Events = m.MatchEvents(events, r)
	return res
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
