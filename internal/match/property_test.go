package match

import (
	"flag"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/xdr"

	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
)

// The matcher's verdicts are only trustworthy if they depend on what a
// SEP defines (function names and the types at each position) and on
// nothing else. These property tests generate random interfaces, rule files
// and matcher settings and check the invariants that follow from that
// (#314). Example-based tests in match_test.go pin a few points; these
// check the shape of the whole function.
//
// Each property runs propertyCases generated cases. The generator is
// seeded, so a failure names its seed and case and reproduces with
// go test ./internal/match -run <Test> -property.seed=<seed>.

const propertyCases = 1000

var propertySeed = flag.Uint64("property.seed", 1, "seed for the matcher property tests; 0 picks one from the clock")

// propertyRand returns the seeded source for one property test, logging
// the seed so any failure can be replayed.
func propertyRand(t *testing.T) (*rand.Rand, uint64) {
	t.Helper()
	seed := *propertySeed
	if seed == 0 {
		seed = uint64(time.Now().UnixNano())
	}
	t.Logf("property seed %d (replay with -property.seed=%d)", seed, seed)
	return rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)), seed // #nosec G404 -- deterministic random input is intentional for reproducible property tests
}

// scalarSpecTypes is every scalar the spec format defines, the set
// sepmeta.TypeName renders by name. TestPropertyGeneratorCoversEveryType
// checks this list, and the containers below, against the XDR enum itself,
// so a new spec type in a go-stellar-sdk bump fails here instead of going
// ungenerated.
var scalarSpecTypes = []xdr.ScSpecType{
	xdr.ScSpecTypeScSpecTypeVal, xdr.ScSpecTypeScSpecTypeBool, xdr.ScSpecTypeScSpecTypeVoid,
	xdr.ScSpecTypeScSpecTypeError, xdr.ScSpecTypeScSpecTypeU32, xdr.ScSpecTypeScSpecTypeI32,
	xdr.ScSpecTypeScSpecTypeU64, xdr.ScSpecTypeScSpecTypeI64, xdr.ScSpecTypeScSpecTypeTimepoint,
	xdr.ScSpecTypeScSpecTypeDuration, xdr.ScSpecTypeScSpecTypeU128, xdr.ScSpecTypeScSpecTypeI128,
	xdr.ScSpecTypeScSpecTypeU256, xdr.ScSpecTypeScSpecTypeI256, xdr.ScSpecTypeScSpecTypeBytes,
	xdr.ScSpecTypeScSpecTypeString, xdr.ScSpecTypeScSpecTypeSymbol, xdr.ScSpecTypeScSpecTypeAddress,
	xdr.ScSpecTypeScSpecTypeMuxedAddress,
}

// containerSpecTypes is every parameterised spec type, user-defined
// types included.
var containerSpecTypes = []xdr.ScSpecType{
	xdr.ScSpecTypeScSpecTypeOption, xdr.ScSpecTypeScSpecTypeResult, xdr.ScSpecTypeScSpecTypeVec,
	xdr.ScSpecTypeScSpecTypeMap, xdr.ScSpecTypeScSpecTypeTuple, xdr.ScSpecTypeScSpecTypeBytesN,
	xdr.ScSpecTypeScSpecTypeUdt,
}

// typeGen generates spec types and records what it produced, so the
// coverage test can prove every kind is reachable.
type typeGen struct {
	r      *rand.Rand
	udts   []string // names of the user-defined types declared so far
	seen   map[xdr.ScSpecType]int
	nested int // types generated with a container inside a container
	kinds  map[sepmeta.UDTKind]int
}

func newTypeGen(r *rand.Rand) *typeGen {
	return &typeGen{r: r, seen: map[xdr.ScSpecType]int{}, kinds: map[sepmeta.UDTKind]int{}}
}

const maxTypeDepth = 3

// specType returns a random type. udtLimit bounds which declared
// user-defined types it may reference (all of them when negative), so a
// struct field only refers to types declared before it and the type graph
// stays acyclic.
func (g *typeGen) specType(depth, udtLimit int) xdr.ScSpecTypeDef {
	udts := g.udts
	if udtLimit >= 0 && udtLimit < len(udts) {
		udts = udts[:udtLimit]
	}
	choices := len(scalarSpecTypes) + 1 // scalars and BytesN never nest
	if len(udts) > 0 {
		choices++
	}
	if depth < maxTypeDepth {
		choices += 5 // Option, Result, Vec, Map, Tuple
	}
	pick := g.r.IntN(choices)
	if pick < len(scalarSpecTypes) {
		t := scalarSpecTypes[pick]
		g.seen[t]++
		return xdr.ScSpecTypeDef{Type: t}
	}
	pick -= len(scalarSpecTypes)
	if pick == 0 {
		g.seen[xdr.ScSpecTypeScSpecTypeBytesN]++
		n := []uint32{4, 20, 32, 64}[g.r.IntN(4)]
		return xdr.ScSpecTypeDef{Type: xdr.ScSpecTypeScSpecTypeBytesN, BytesN: &xdr.ScSpecTypeBytesN{N: xdr.Uint32(n)}}
	}
	pick--
	if len(udts) > 0 {
		if pick == 0 {
			g.seen[xdr.ScSpecTypeScSpecTypeUdt]++
			return xdr.ScSpecTypeDef{Type: xdr.ScSpecTypeScSpecTypeUdt, Udt: &xdr.ScSpecTypeUdt{Name: udts[g.r.IntN(len(udts))]}}
		}
		pick--
	}
	if depth > 0 {
		g.nested++
	}
	inner := func() xdr.ScSpecTypeDef { return g.specType(depth+1, udtLimit) }
	switch pick {
	case 0:
		g.seen[xdr.ScSpecTypeScSpecTypeOption]++
		return xdr.ScSpecTypeDef{Type: xdr.ScSpecTypeScSpecTypeOption, Option: &xdr.ScSpecTypeOption{ValueType: inner()}}
	case 1:
		g.seen[xdr.ScSpecTypeScSpecTypeResult]++
		return xdr.ScSpecTypeDef{Type: xdr.ScSpecTypeScSpecTypeResult, Result: &xdr.ScSpecTypeResult{OkType: inner(), ErrorType: inner()}}
	case 2:
		g.seen[xdr.ScSpecTypeScSpecTypeVec]++
		return xdr.ScSpecTypeDef{Type: xdr.ScSpecTypeScSpecTypeVec, Vec: &xdr.ScSpecTypeVec{ElementType: inner()}}
	case 3:
		g.seen[xdr.ScSpecTypeScSpecTypeMap]++
		return xdr.ScSpecTypeDef{Type: xdr.ScSpecTypeScSpecTypeMap, Map: &xdr.ScSpecTypeMap{KeyType: inner(), ValueType: inner()}}
	default:
		g.seen[xdr.ScSpecTypeScSpecTypeTuple]++
		values := make([]xdr.ScSpecTypeDef, 1+g.r.IntN(3))
		for i := range values {
			values[i] = inner()
		}
		return xdr.ScSpecTypeDef{Type: xdr.ScSpecTypeScSpecTypeTuple, Tuple: &xdr.ScSpecTypeTuple{ValueTypes: values}}
	}
}

// ruleType is specType restricted to what a rule file can spell: a type
// whose rendering starts with a tuple's "(" fails typeRe, so it is drawn
// again. It returns the spec type alongside its canonical name.
func (g *typeGen) ruleType(udtLimit int) (xdr.ScSpecTypeDef, string) {
	for {
		t := g.specType(0, udtLimit)
		if name := sepmeta.TypeName(t); typeRe.MatchString(name) {
			return t, name
		}
	}
}

// propCase is one generated input: rule files, a spec and a matcher.
type propCase struct {
	rule     RuleFile
	spec     []xdr.ScSpecEntry
	matcher  Matcher
	required []string // the required ones among them, own and required SEPs'
	desc     string
}

func (c propCase) match() Result {
	return c.matcher.Match(sepmeta.Functions(c.spec), c.rule)
}

// withSpec returns c with spec replaced, rebuilding the matcher's type
// table from the new spec when c uses one, exactly as an indexer would.
func (c propCase) withSpec(spec []xdr.ScSpecEntry) propCase {
	c.spec = spec
	if c.matcher.TypeTable != nil {
		c.matcher.TypeTable = sepmeta.UDTTable(spec)
	}
	return c
}

// fnSpec is one function a rule file defines, with a spec signature that
// satisfies it.
type fnSpec struct {
	name    string
	inputs  []xdr.ScSpecTypeDef
	outputs []xdr.ScSpecTypeDef
}

// genRule builds a valid rule file whose function names all start with
// prefix, and returns, per function, a spec signature that fits it.
func genRule(g *typeGen, sep int, prefix string, required, optional int, types map[string]UDTRule) (RuleFile, []fnSpec, []fnSpec) {
	r := RuleFile{
		SEP:            sep,
		RulesetVersion: fmt.Sprintf("sep%d-v0.1.0", sep),
		Source:         "generated by property_test.go for #314",
		Required:       []FnRule{},
		Optional:       []FnRule{},
		Types:          types,
	}
	build := func(name string) (FnRule, fnSpec) {
		rule := FnRule{Fn: name, Inputs: [][]string{}, Output: []string{}}
		sig := fnSpec{name: name}
		for range g.r.IntN(5) {
			t, tn := g.ruleType(-1)
			alts := []string{tn}
			if g.r.IntN(3) == 0 { // a second accepted type, like transfer.to
				if _, alt := g.ruleType(-1); alt != tn {
					alts = append(alts, alt)
				}
			}
			rule.Inputs = append(rule.Inputs, alts)
			sig.inputs = append(sig.inputs, t)
		}
		if g.r.IntN(4) != 0 {
			t, tn := g.ruleType(-1)
			rule.Output = []string{tn}
			sig.outputs = []xdr.ScSpecTypeDef{t}
		}
		return rule, sig
	}
	var req, opt []fnSpec
	for i := range required {
		rule, sig := build(fmt.Sprintf("%sreq%d", prefix, i))
		r.Required = append(r.Required, rule)
		req = append(req, sig)
	}
	for i := range optional {
		rule, sig := build(fmt.Sprintf("%sopt%d", prefix, i))
		r.Optional = append(r.Optional, rule)
		opt = append(opt, sig)
	}
	return r, req, opt
}

// genUDTs declares up to four user-defined types, each kind reachable,
// and returns their spec entries and the rule-file form of the same
// structure (for matchers that compare by structure).
func genUDTs(g *typeGen) ([]xdr.ScSpecEntry, map[string]UDTRule) {
	var entries []xdr.ScSpecEntry
	rules := map[string]UDTRule{}
	for i := range g.r.IntN(5) {
		name := fmt.Sprintf("Udt%d", i)
		g.udts = append(g.udts, name)
		switch g.r.IntN(4) {
		case 0:
			g.kinds[sepmeta.UDTKindStruct]++
			s := &xdr.ScSpecUdtStructV0{Name: name}
			rule := UDTRule{Kind: "struct", Fields: [][]string{}}
			for f := range 1 + g.r.IntN(3) {
				t, tn := g.ruleType(i)
				s.Fields = append(s.Fields, xdr.ScSpecUdtStructFieldV0{Name: fmt.Sprintf("field%d", f), Type: t})
				rule.Fields = append(rule.Fields, []string{tn})
			}
			entries = append(entries, xdr.ScSpecEntry{Kind: xdr.ScSpecEntryKindScSpecEntryUdtStructV0, UdtStructV0: s})
			rules[name] = rule
		case 1:
			g.kinds[sepmeta.UDTKindUnion]++
			u := &xdr.ScSpecUdtUnionV0{Name: name}
			rule := UDTRule{Kind: "union", Cases: [][]string{}}
			for c := range 1 + g.r.IntN(3) {
				caseName := fmt.Sprintf("Case%d", c)
				if g.r.IntN(3) == 0 {
					u.Cases = append(u.Cases, xdr.ScSpecUdtUnionCaseV0{
						Kind:     xdr.ScSpecUdtUnionCaseV0KindScSpecUdtUnionCaseVoidV0,
						VoidCase: &xdr.ScSpecUdtUnionCaseVoidV0{Name: caseName},
					})
					rule.Cases = append(rule.Cases, []string{})
					continue
				}
				tc := &xdr.ScSpecUdtUnionCaseTupleV0{Name: caseName}
				var names []string
				// The rule-file validator rejects a type repeated within one
				// union case, so a case's types are drawn distinct.
				for range 1 + g.r.IntN(2) {
					t, tn := g.ruleType(i)
					if slices.Contains(names, tn) {
						continue
					}
					tc.Type = append(tc.Type, t)
					names = append(names, tn)
				}
				u.Cases = append(u.Cases, xdr.ScSpecUdtUnionCaseV0{Kind: xdr.ScSpecUdtUnionCaseV0KindScSpecUdtUnionCaseTupleV0, TupleCase: tc})
				rule.Cases = append(rule.Cases, names)
			}
			entries = append(entries, xdr.ScSpecEntry{Kind: xdr.ScSpecEntryKindScSpecEntryUdtUnionV0, UdtUnionV0: u})
			rules[name] = rule
		case 2:
			g.kinds[sepmeta.UDTKindEnum]++
			e := &xdr.ScSpecUdtEnumV0{Name: name, Cases: []xdr.ScSpecUdtEnumCaseV0{{Name: "A", Value: 0}, {Name: "B", Value: 1}}}
			entries = append(entries, xdr.ScSpecEntry{Kind: xdr.ScSpecEntryKindScSpecEntryUdtEnumV0, UdtEnumV0: e})
			rules[name] = UDTRule{Kind: "enum"}
		default:
			g.kinds[sepmeta.UDTKindErrorEnum]++
			e := &xdr.ScSpecUdtErrorEnumV0{Name: name, Cases: []xdr.ScSpecUdtErrorEnumCaseV0{{Name: "Failed", Value: 1}}}
			entries = append(entries, xdr.ScSpecEntry{Kind: xdr.ScSpecEntryKindScSpecEntryUdtErrorEnumV0, UdtErrorEnumV0: e})
			rules[name] = UDTRule{Kind: "error_enum"}
		}
	}
	return entries, rules
}

// fnEntry renders a signature as a spec function entry with generated
// parameter names.
func fnEntry(r *rand.Rand, name string, inputs, outputs []xdr.ScSpecTypeDef) xdr.ScSpecEntry {
	f := &xdr.ScSpecFunctionV0{Name: xdr.ScSymbol(name), Outputs: outputs}
	for i, t := range inputs {
		f.Inputs = append(f.Inputs, xdr.ScSpecFunctionInputV0{Name: paramName(r, i), Type: t})
	}
	return xdr.ScSpecEntry{Kind: xdr.ScSpecEntryKindScSpecEntryFunctionV0, FunctionV0: f}
}

// paramName draws a parameter name within the spec's 30-byte limit.
func paramName(r *rand.Rand, i int) string {
	const letters = "abcdefghijklmnopqrstuvwxyz_"
	b := make([]byte, 1+r.IntN(12))
	for j := range b {
		b[j] = letters[r.IntN(len(letters))]
	}
	return fmt.Sprintf("%s%d", b, i)
}

// genCase builds one case. Every rule-file function is independently
// present and fitting, absent, present with wrong types, or present twice;
// unrelated functions and user-defined type declarations are mixed in; and
// the whole spec is shuffled.
func genCase(g *typeGen) propCase {
	r := g.r
	g.udts = nil
	udtEntries, udtRules := genUDTs(g)

	byStructure := r.IntN(2) == 0
	var ruleTypes map[string]UDTRule
	if byStructure && len(udtRules) > 0 {
		ruleTypes = udtRules
	}

	mainSEP := 1 + r.IntN(999999)
	rule, req, opt := genRule(g, mainSEP, "", 1+r.IntN(6), r.IntN(4), ruleTypes)
	c := propCase{rule: rule}
	all := append(append([]fnSpec{}, req...), opt...)
	for _, s := range req {
		c.required = append(c.required, s.name)
	}

	// Composite rules: up to two required SEPs, each loaded into the
	// matcher's Rulesets or deliberately left unloaded.
	rulesetsMode := r.IntN(3) // 0: nil Rulesets, 1: empty, 2: populated
	rulesets := map[int]RuleFile{}
	for i := range r.IntN(3) {
		sep := mainSEP + 1 + i
		if sep > 999999 {
			break
		}
		rule.Requires = append(rule.Requires, sep)
		reqRule, reqFns, _ := genRule(g, sep, fmt.Sprintf("s%d_", i), 1+r.IntN(4), 0, ruleTypes)
		if rulesetsMode == 2 && r.IntN(4) != 0 {
			rulesets[sep] = reqRule
			all = append(all, reqFns...)
			for _, s := range reqFns {
				c.required = append(c.required, s.name)
			}
		}
	}
	c.rule = rule
	if err := rule.validate(); err != nil {
		panic(fmt.Sprintf("generator built an invalid rule file: %v", err))
	}
	var spec []xdr.ScSpecEntry
	spec = append(spec, udtEntries...)
	outcomes := map[string]int{}
	for _, s := range all {
		switch r.IntN(7) {
		case 0, 1, 2, 3: // fits
			spec = append(spec, fnEntry(r, s.name, s.inputs, s.outputs))
			outcomes["fits"]++
		case 4: // absent
			outcomes["absent"]++
		case 5: // wrong types: one more input than the rule allows
			spec = append(spec, fnEntry(r, s.name, append(slices.Clone(s.inputs), g.specType(0, -1)), s.outputs))
			outcomes["wrong"]++
		default: // present twice, which is ambiguous
			spec = append(spec, fnEntry(r, s.name, s.inputs, s.outputs), fnEntry(r, s.name, s.inputs, s.outputs))
			outcomes["duplicate"]++
		}
	}
	for i := range r.IntN(4) {
		spec = append(spec, unrelatedFn(g, i))
	}
	r.Shuffle(len(spec), func(i, j int) { spec[i], spec[j] = spec[j], spec[i] })
	c.spec = spec

	c.matcher = Matcher{PartialThreshold: []float64{0, 0.25, 0.5, 0.75, 1}[r.IntN(5)]}
	switch rulesetsMode {
	case 1:
		c.matcher.Rulesets = map[int]RuleFile{}
	case 2:
		c.matcher.Rulesets = rulesets
	}
	if byStructure {
		c.matcher.TypeTable = sepmeta.UDTTable(spec)
	}
	c.desc = fmt.Sprintf("sep %d, %d required, %d optional, requires %v (rulesets mode %d), by structure %v, threshold %v, outcomes %v",
		rule.SEP, len(rule.Required), len(rule.Optional), rule.Requires, rulesetsMode, byStructure, c.matcher.PartialThreshold, outcomes)
	return c
}

// unrelatedFn is a function no generated rule file mentions: rule
// function names never start with "unrelated_".
func unrelatedFn(g *typeGen, i int) xdr.ScSpecEntry {
	var inputs, outputs []xdr.ScSpecTypeDef
	for range g.r.IntN(4) {
		inputs = append(inputs, g.specType(0, -1))
	}
	if g.r.IntN(2) == 0 {
		outputs = []xdr.ScSpecTypeDef{g.specType(0, -1)}
	}
	return fnEntry(g.r, fmt.Sprintf("unrelated_%d_%d", i, g.r.IntN(1000)), inputs, outputs)
}

// statusRank orders the statuses Match can return, worst first.
func statusRank(s Status) int {
	switch s {
	case StatusMismatch:
		return 0
	case StatusPartial:
		return 1
	case StatusMatch:
		return 2
	}
	return -1
}

// forEachCase runs check on propertyCases generated cases.
func forEachCase(t *testing.T, check func(t *testing.T, g *typeGen, c propCase)) {
	t.Helper()
	r, seed := propertyRand(t)
	g := newTypeGen(r)
	for i := range propertyCases {
		c := genCase(g)
		check(t, g, c)
		if t.Failed() {
			t.Fatalf("seed %d, case %d failed: %s", seed, i, c.desc)
		}
	}
}

// TestPropertyRenamingParametersNeverChangesTheResult: renaming every
// function parameter leaves the whole result unchanged, not only its status.
// A SEP's interface is its types; what an author called a parameter is not
// part of it.
func TestPropertyRenamingParametersNeverChangesTheResult(t *testing.T) {
	forEachCase(t, func(t *testing.T, g *typeGen, c propCase) {
		renamed := make([]xdr.ScSpecEntry, len(c.spec))
		for i, e := range c.spec {
			if e.FunctionV0 != nil {
				f := *e.FunctionV0
				f.Inputs = slices.Clone(f.Inputs)
				for j := range f.Inputs {
					f.Inputs[j].Name = paramName(g.r, j) + "_renamed"
				}
				e.FunctionV0 = &f
			}
			renamed[i] = e
		}
		before, after := c.match(), c.withSpec(renamed).match()
		if !reflect.DeepEqual(before, after) {
			t.Errorf("renaming parameters changed the result:\nbefore %+v\nafter  %+v", before, after)
		}
	})
}

// TestPropertyAddingUnrelatedFunctionsNeverLowersTheStatus: functions no
// rule file mentions never lower the status. They are ignored, so the
// test also holds the stronger claim that status, ok_count and the
// missing and mismatched lists do not move at all.
func TestPropertyAddingUnrelatedFunctionsNeverLowersTheStatus(t *testing.T) {
	forEachCase(t, func(t *testing.T, g *typeGen, c propCase) {
		spec := slices.Clone(c.spec)
		for i := range 1 + g.r.IntN(4) {
			at := g.r.IntN(len(spec) + 1)
			spec = slices.Insert(spec, at, unrelatedFn(g, 100+i))
		}
		before, after := c.match(), c.withSpec(spec).match()
		if statusRank(after.Status) < statusRank(before.Status) {
			t.Errorf("adding unrelated functions lowered the status from %s to %s", before.Status, after.Status)
		}
		if after.Status != before.Status || after.OKCount != before.OKCount ||
			!slices.Equal(after.Missing, before.Missing) || !reflect.DeepEqual(after.Mismatched, before.Mismatched) {
			t.Errorf("adding unrelated functions changed the verdict:\nbefore %s ok=%d missing=%v mismatched=%v\nafter  %s ok=%d missing=%v mismatched=%v",
				before.Status, before.OKCount, before.Missing, before.Mismatched,
				after.Status, after.OKCount, after.Missing, after.Mismatched)
		}
	})
}

// TestPropertyRemovingARequiredFunctionNeverRaisesTheStatus: deleting
// every spec entry for one required function, the rule file's own or a
// required SEP's, never raises the status or ok_count.
func TestPropertyRemovingARequiredFunctionNeverRaisesTheStatus(t *testing.T) {
	forEachCase(t, func(t *testing.T, g *typeGen, c propCase) {
		victim := c.required[g.r.IntN(len(c.required))]
		spec := slices.DeleteFunc(slices.Clone(c.spec), func(e xdr.ScSpecEntry) bool {
			return e.FunctionV0 != nil && string(e.FunctionV0.Name) == victim
		})
		before, after := c.match(), c.withSpec(spec).match()
		if statusRank(after.Status) > statusRank(before.Status) {
			t.Errorf("removing required %s raised the status from %s to %s", victim, before.Status, after.Status)
		}
		if after.OKCount > before.OKCount {
			t.Errorf("removing required %s raised ok_count from %d to %d", victim, before.OKCount, after.OKCount)
		}
	})
}

// verdict is the part of a Result that must not depend on spec order.
// Extra is compared as a set: it lists unrelated names in spec order,
// which is evidence of what the spec contains, not part of the verdict.
type verdict struct {
	Status          Status
	OKCount         int
	RequiredCount   int
	Missing         []string
	Mismatched      []string // fn/reason/optional for each entry
	MatchedVariants map[string]string
	Coverage        Coverage
	Extra           []string
}

func verdictOf(res Result) verdict {
	v := verdict{
		Status: res.Status, OKCount: res.OKCount, RequiredCount: res.RequiredCount,
		Missing: res.Missing, MatchedVariants: res.MatchedVariants, Coverage: res.Coverage,
		Extra: slices.Sorted(slices.Values(res.Extra)),
	}
	for _, m := range res.Mismatched {
		v.Mismatched = append(v.Mismatched, fmt.Sprintf("%s/%s/%v", m.Fn, m.Reason, m.Optional))
	}
	slices.Sort(v.Mismatched)
	return v
}

// TestPropertyFunctionOrderNeverMatters: shuffling the spec's entries
// (functions and type declarations alike) never changes the verdict.
func TestPropertyFunctionOrderNeverMatters(t *testing.T) {
	forEachCase(t, func(t *testing.T, g *typeGen, c propCase) {
		spec := slices.Clone(c.spec)
		g.r.Shuffle(len(spec), func(i, j int) { spec[i], spec[j] = spec[j], spec[i] })
		before, after := verdictOf(c.match()), verdictOf(c.withSpec(spec).match())
		if !reflect.DeepEqual(before, after) {
			t.Errorf("reordering the spec changed the verdict:\nbefore %+v\nafter  %+v", before, after)
		}
	})
}

// TestPropertyOKCountIsRequiredMinusMissingAndMismatched: every required
// function is exactly one of ok, missing or mismatched, so
// ok_count = required_count - missing - mismatched, counting only
// mismatches of required functions (an optional one is listed but never
// counted). Coverage repeats ok_count and must agree.
func TestPropertyOKCountIsRequiredMinusMissingAndMismatched(t *testing.T) {
	forEachCase(t, func(t *testing.T, _ *typeGen, c propCase) {
		res := c.match()
		mismatchedRequired := 0
		for _, m := range res.Mismatched {
			if !m.Optional {
				mismatchedRequired++
			}
		}
		if want := res.RequiredCount - len(res.Missing) - mismatchedRequired; res.OKCount != want {
			t.Errorf("ok_count %d != required_count %d - missing %d - mismatched %d = %d (missing %v, mismatched %v)",
				res.OKCount, res.RequiredCount, len(res.Missing), mismatchedRequired, want, res.Missing, res.Mismatched)
		}
		if res.Coverage.RequiredOK != res.OKCount {
			t.Errorf("coverage.required_ok %d != ok_count %d", res.Coverage.RequiredOK, res.OKCount)
		}
		if res.Status == StatusMatch && (len(res.Missing) > 0 || mismatchedRequired > 0) {
			t.Errorf("status match with missing %v and mismatched %v", res.Missing, res.Mismatched)
		}
	})
}

// TestPropertyGeneratorCoversEveryType checks the generator against the
// spec format itself: across propertyCases cases it must produce every
// type the XDR ScSpecType enum defines, containers nested in containers,
// and every kind of user-defined type. Otherwise the properties above
// would silently hold only for the types it happens to reach.
func TestPropertyGeneratorCoversEveryType(t *testing.T) {
	r, _ := propertyRand(t)
	g := newTypeGen(r)
	for range propertyCases {
		genCase(g)
	}

	known := map[xdr.ScSpecType]bool{}
	for _, s := range append(slices.Clone(scalarSpecTypes), containerSpecTypes...) {
		known[s] = true
	}
	var enum xdr.ScSpecType
	for v := int32(0); v <= 4096; v++ {
		if !enum.ValidEnum(v) {
			continue
		}
		st := xdr.ScSpecType(v)
		if !known[st] {
			t.Errorf("ScSpecType %s (%d) is in the XDR enum but not in scalarSpecTypes or containerSpecTypes", st, v)
			continue
		}
		if name := sepmeta.TypeName(xdr.ScSpecTypeDef{Type: st}); strings.HasPrefix(name, "unknown:") {
			t.Errorf("sepmeta.TypeName does not know ScSpecType %s", st)
		}
		if g.seen[st] == 0 {
			t.Errorf("the generator never produced ScSpecType %s", st)
		}
	}
	if g.nested == 0 {
		t.Error("the generator never nested a container inside a container")
	}
	for _, k := range []sepmeta.UDTKind{sepmeta.UDTKindStruct, sepmeta.UDTKindUnion, sepmeta.UDTKindEnum, sepmeta.UDTKindErrorEnum} {
		if g.kinds[k] == 0 {
			t.Errorf("the generator never declared a %s", k)
		}
	}
	t.Logf("types generated: %v; nested containers: %d; user-defined kinds: %v", g.seen, g.nested, g.kinds)
}
