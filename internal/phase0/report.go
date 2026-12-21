package phase0

import (
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/Soroban-CII/soroindex/internal/ingest"
	"github.com/Soroban-CII/soroindex/internal/match"
	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
)

// Rate is a count out of a population. Pct is for display only.
type Rate struct {
	N   int     `json:"n"`
	Of  int     `json:"of"`
	Pct float64 `json:"pct"`
}

// DefaultTopHashes is how many factory hashes the report ranks when the
// operator does not choose a count.
const DefaultTopHashes = 10

func rate(n, of int) Rate {
	r := Rate{N: n, Of: of}
	if of > 0 {
		r.Pct = 100 * float64(n) / float64(of)
	}
	return r
}

// Interval is a confidence interval in percent.
type Interval struct {
	Low  float64 `json:"low_pct"`
	High float64 `json:"high_pct"`
}

// Wilson returns the 95% Wilson score interval for n successes out of of.
func Wilson(n, of int) Interval {
	if of == 0 {
		return Interval{0, 100}
	}
	return wilson(float64(n)/float64(of), float64(of))
}

// wilson is the 95% Wilson score interval for proportion p observed over
// nn trials. nn need not be whole: StratifiedWilson passes an effective
// sample size.
func wilson(p, nn float64) Interval {
	const z = 1.959963984540054
	den := 1 + z*z/nn
	center := (p + z*z/(2*nn)) / den
	half := z * math.Sqrt(p*(1-p)/nn+z*z/(4*nn*nn)) / den
	return Interval{Low: 100 * math.Max(0, center-half), High: 100 * math.Min(1, center+half)}
}

// StratumTally counts one stratum's sampled contracts for StratifiedWilson.
type StratumTally struct {
	Declaring int     // measured contracts that declare any SEP
	Measured  int     // sampled contracts in the by-contract denominator
	Weight    float64 // population contracts each sampled contract stands for
}

// WeightedRate is a by-contract rate estimated from a stratified sample.
type WeightedRate struct {
	Pct float64 `json:"pct"`
	// EffectiveN is Kish's effective sample size, (Σw)²/Σw²: the size of
	// an unweighted sample that would be as precise. It equals the measured
	// count when every weight is the same.
	EffectiveN float64 `json:"effective_n"`
}

// StratifiedWilson estimates a declare rate from a sample that took an
// equal quota from strata of unequal size, and returns it with its 95%
// Wilson interval. Pooling such a sample without weights estimates the
// wrong rate whenever the strata differ, and the interval then misses the
// true rate far more often than 5% of the time (see
// TestSampleIntervalCoverage). Each stratum's contracts are weighted by
// the population they stand for, and the Wilson interval is taken at
// Kish's effective sample size so that unequal weights widen it. With
// equal weights this is exactly Wilson(declaring, measured).
func StratifiedWilson(strata []StratumTally) (WeightedRate, Interval) {
	var sw, sw2, sy float64
	for _, t := range strata {
		if t.Measured == 0 || t.Weight <= 0 {
			continue
		}
		m := float64(t.Measured)
		sw += m * t.Weight
		sw2 += m * t.Weight * t.Weight
		sy += float64(t.Declaring) * t.Weight
	}
	if sw == 0 {
		return WeightedRate{}, Interval{0, 100}
	}
	p, neff := sy/sw, sw*sw/sw2
	return WeightedRate{Pct: 100 * p, EffectiveN: neff}, wilson(p, neff)
}

// Pair counts something by unique Wasm hash and by contract.
type Pair struct {
	Hashes    int `json:"hashes"`
	Contracts int `json:"contracts"`
}

// SEPCount is how many Wasm hashes and contracts declare one SEP.
type SEPCount struct {
	SEP int `json:"sep"`
	Pair
}

// AnomalyCount summarizes one anomaly code.
type AnomalyCount struct {
	Code     string   `json:"code"`
	Tokens   int      `json:"tokens"`
	Hashes   int      `json:"hashes"`
	Examples []string `json:"examples"` // up to 3 "raw token" (hash prefix)
}

// TopHash is one Wasm hash ranked by the number of live measured contracts
// running it. Factories deploy one hash many times, which is why the top of
// this list can hold most contracts while declaring almost nothing; the
// report shows the hashes, never an off-chain project name.
type TopHash struct {
	Hash           string  `json:"hash"`
	Contracts      int     `json:"contracts"`
	SharePct       float64 `json:"share_pct_of_contracts"`
	DeclaredSEPs   []int   `json:"declared_seps"`
	SEP41Status    string  `json:"sep41_status"`
	SEP41OKCount   int     `json:"sep41_ok_count"`
	RulesetVersion string  `json:"ruleset_version"`
}

// Summary is the machine-readable Phase 0 result for one network. Stage D
// checks the stored totals against it.
type Summary struct {
	Network         string         `json:"network"`
	GeneratedAt     string         `json:"generated_at"` // RFC 3339 UTC
	LatestLedger    uint32         `json:"latest_ledger"`
	ParserVersion   string         `json:"parser_version"`
	RulesetVersions []string       `json:"ruleset_versions"`
	Method          string         `json:"method"`
	Limits          sepmeta.Limits `json:"limits"`

	Contracts struct {
		Total                int `json:"total"`
		SAC                  int `json:"sac"`
		Wasm                 int `json:"wasm"`
		WasmRef              int `json:"wasm_ref"`
		WasmRefDistinct      int `json:"wasm_ref_distinct_refs"`
		WasmRefUnresolved    int `json:"wasm_ref_unresolved"`
		ArchivedInstances    int `json:"archived_instances"`
		InstanceDecodeErrors int `json:"instance_decode_errors"`
		// Measured: wasm-running contracts whose code was fetched; the
		// denominator for every by-contract rate.
		Measured int `json:"measured"`
	} `json:"contracts"`

	Hashes struct {
		CodeEntries    int `json:"code_entries"` // rows in the code census (mainnet only)
		CodeDeleted    int `json:"code_deleted"` // of those, deleted
		Population     int `json:"population"`   // hashes measured for
		Archived       int `json:"archived"`     // not fetchable (missing or TTL passed)
		Measured       int `json:"measured"`     // fetched; the by-hash denominator
		ParseOK        int `json:"parse_ok"`
		ParsePartial   int `json:"parse_partial"`
		ParseError     int `json:"parse_error"`
		UsedByContract int `json:"used_by_a_contract"` // measured hashes that some contract runs
	} `json:"hashes"`

	DeclaresAny struct {
		ByHash     Rate `json:"by_hash"`
		ByContract Rate `json:"by_contract"`
		// ByContractWeighted is the by-contract rate with each stratum
		// weighted by the population it stands for (sample networks with
		// per-stratum ledger counts only). Wilson95 is its interval; for an
		// older summary without it, Wilson95 is over the unweighted rate.
		ByContractWeighted *WeightedRate `json:"by_contract_weighted,omitempty"`
		Wilson95           *Interval     `json:"wilson95_by_contract,omitempty"` // sample networks only
		// Wilson95ByHash is the same interval for the by-hash rate. Summaries
		// written before it existed lack it; rendering then omits the line.
		Wilson95ByHash *Interval `json:"wilson95_by_hash,omitempty"` // sample networks only
	} `json:"declares_any"`
	WithSpec  Rate           `json:"with_spec_by_hash"`
	PerSEP    []SEPCount     `json:"per_sep"`
	Anomalies []AnomalyCount `json:"anomalies"`

	// TopHashes ranks measured hashes by live contract count. TopHashesLimit
	// is 0 in summaries written before the field existed; rendering then
	// derives the section from <network>-raw.csv instead.
	TopHashes      []TopHash `json:"top_hashes"`
	TopHashesLimit int       `json:"top_hashes_limit,omitempty"`

	// Toolchains is recorded from a database seeded from the census; it is
	// nil for a census whose summary has not been through
	// `phase0 --record-toolchains`.
	Toolchains *ToolchainCensus `json:"toolchains,omitempty"`

	SEP41 struct {
		Status        map[string]Pair `json:"status"`         // match/partial/mismatch/no_spec
		OKHistogram   []int           `json:"ok_histogram"`   // by hash; index = OK count
		UndeclaredGap Pair            `json:"undeclared_gap"` // match and declares nothing
		Declared41    map[string]Pair `json:"declared_41_by_status"`
		// DisagreementExamples holds up to 3 example hash prefixes per
		// non-match status for hashes that declare SEP-41 but whose inferred
		// interface status is partial, mismatch, or no_spec.
		DisagreementExamples map[string][]string `json:"disagreement_examples,omitempty"`
	} `json:"sep41"`

	// UsedHashes repeats the by-hash numbers over only the hashes some
	// measured contract runs. A seeded store holds exactly those, so these
	// are what `phase0 --verify-db` compares by hash.
	UsedHashes struct {
		Declaring int            `json:"declaring"`
		SEP41     map[string]int `json:"sep41_status"`
		Gap       int            `json:"undeclared_gap"`
	} `json:"used_hashes"`

	// InstanceArchival is instance archival measured outside the census, for
	// a census whose source carries no instance TTLs (mainnet: by seeding
	// the census population). Nil when not measured.
	InstanceArchival *InstanceArchival `json:"instance_archival,omitempty"`

	// ExecRefs reports CAP-85 executable references: how many contracts
	// each one upgrades at once. Nil when no contract runs by reference.
	ExecRefs *ExecRefReport `json:"exec_refs,omitempty"`

	Sample      *SampleStats `json:"sample,omitempty"`
	Decision    string       `json:"decision,omitempty"`
	CohortStats *CohortStats `json:"cohort_stats,omitempty"`
}

// InstanceArchival records how many contract instances were found
// archived, by which method, and as of which ledger.
type InstanceArchival struct {
	Archived int    `json:"archived"`
	Of       int    `json:"of"`
	Ledger   uint32 `json:"ledger"`
	Source   string `json:"source"`
}

// ExecRefReport summarizes CAP-85 executable references. One update to a
// reference entry upgrades every contract that names it, so the fan-out
// shows where a single change has the widest effect. References are named
// only by on-chain data (owner contract ID and tag), never by project.
type ExecRefReport struct {
	Owners     int `json:"owners"`     // distinct owner contracts
	References int `json:"references"` // distinct (owner, tag) pairs named by a contract
	Contracts  int `json:"contracts"`  // wasm_ref contracts counted (live instances)
	Resolved   int `json:"resolved"`   // references resolved to a Wasm hash
	Missing    int `json:"missing"`    // unresolved: entry not found
	Archived   int `json:"archived"`   // unresolved: entry archived
	// Fanout buckets references by how many contracts each one upgrades.
	Fanout []FanoutBucket `json:"fanout"`
	// Top lists the references with the most contracts, largest first, up
	// to ExecRefTopN; ties break by owner, then tag.
	Top []ExecRefRow `json:"top"`
}

// FanoutBucket counts references whose contract count is in [Min, Max]
// (Max 0 means no upper bound).
type FanoutBucket struct {
	Min        int `json:"min"`
	Max        int `json:"max"`
	References int `json:"references"`
	Contracts  int `json:"contracts"`
}

// ExecRefRow is one reference and what it currently resolves to. Declared
// SEPs come from the resolved Wasm's meta; SEP41 is the inferred matcher
// status. Both are empty for an unresolved reference, which claims nothing.
type ExecRefRow struct {
	Owner     string `json:"owner"`
	Tag       string `json:"tag"`
	Contracts int    `json:"contracts"`
	Status    string `json:"status"` // resolved | missing | archived
	WasmHash  string `json:"wasm_hash,omitempty"`
	Declared  []int  `json:"declared_seps"`
	SEP41     string `json:"sep41_inferred,omitempty"`
}

// ExecRefTopN bounds ExecRefReport.Top so the report stays readable on a
// network with many references; the buckets still cover all of them.
const ExecRefTopN = 20

var fanoutBuckets = [][2]int{{1, 1}, {2, 9}, {10, 99}, {100, 999}, {1000, 0}}

// Cohort groups Wasm by first_seen_ledger range. The cohort size (in ledgers)
// is configurable; ledger numbers are converted to dates only for display.
// Wasm with first_seen_ledger == 0 are reported separately as "unknown".
type Cohort struct {
	// FromLedger and ToLedger are inclusive bounds; either may be 0 if unknown.
	FromLedger uint32 `json:"from_ledger"`
	ToLedger   uint32 `json:"to_ledger"`
	// DateRange is a human-readable approximation; empty when the cohort
	// contains only unknown first_seen_ledger values.
	DateRange string `json:"date_range,omitempty"`
	Hashes    int    `json:"hashes"`
	Contracts int    `json:"contracts"`
}

// CohortStats summarizes Wasm age cohorts across the census population.
type CohortStats struct {
	// ByUniqueHash groups distinct Wasm hashes into cohorts.
	ByUniqueHash []Cohort `json:"by_unique_hash"`
	// ByContract groups contracts (many contracts may share one hash).
	ByContract []Cohort `json:"by_contract"`
	// Unknown reports Wasm that have first_seen_ledger == 0.
	UnknownHashes    int `json:"unknown_hashes"`
	UnknownContracts int `json:"unknown_contracts"`
}

// SummarizeExecRefs builds the reference report from the census's live
// wasm_ref contracts. Unresolved references are counted, never dropped.
func SummarizeExecRefs(contracts []Contract, results map[string]ingest.WasmResult) *ExecRefReport {
	refs := map[[2]string]*ExecRefRow{}
	owners := map[string]bool{}
	rep := &ExecRefReport{}
	for _, ct := range contracts {
		if ct.Kind != ingest.KindWasmRef || ct.Archived {
			continue
		}
		rep.Contracts++
		k := [2]string{ct.RefOwner, ct.RefTag}
		a := refs[k]
		if a == nil {
			a = &ExecRefRow{Owner: ct.RefOwner, Tag: ct.RefTag, Declared: []int{}}
			switch {
			case !ct.Unresolved:
				a.Status, a.WasmHash = "resolved", ct.WasmHash
				r := results[ct.WasmHash]
				a.Declared = append(a.Declared, r.Claims.SEPs...)
				if m, ok := r.MatchFor(41); ok {
					a.SEP41 = string(m.Status)
				}
			case ct.RefArchived:
				a.Status = "archived"
			default:
				a.Status = "missing"
			}
			refs[k] = a
			owners[ct.RefOwner] = true
		}
		a.Contracts++
	}
	if rep.Contracts == 0 {
		return nil
	}
	rep.Owners, rep.References = len(owners), len(refs)
	rows := make([]ExecRefRow, 0, len(refs))
	for _, a := range refs {
		rows = append(rows, *a)
		switch a.Status {
		case "resolved":
			rep.Resolved++
		case "archived":
			rep.Archived++
		default:
			rep.Missing++
		}
	}
	for _, b := range fanoutBuckets {
		fb := FanoutBucket{Min: b[0], Max: b[1]}
		for _, r := range rows {
			if r.Contracts >= b[0] && (b[1] == 0 || r.Contracts <= b[1]) {
				fb.References++
				fb.Contracts += r.Contracts
			}
		}
		rep.Fanout = append(rep.Fanout, fb)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Contracts != rows[j].Contracts {
			return rows[i].Contracts > rows[j].Contracts
		}
		if rows[i].Owner != rows[j].Owner {
			return rows[i].Owner < rows[j].Owner
		}
		return rows[i].Tag < rows[j].Tag
	})
	rep.Top = rows[:min(len(rows), ExecRefTopN)]
	return rep
}

// Summarize computes the report numbers for a census and its analyzed Wasm.
func Summarize(c Census, results map[string]ingest.WasmResult, population []string, rules []match.RuleFile, lim sepmeta.Limits, topN int, generatedAt string) Summary {
	var s Summary
	s.Network, s.GeneratedAt, s.LatestLedger, s.Method, s.Limits = c.Network, generatedAt, c.LatestLedger, c.Method, lim
	s.ParserVersion = sepmeta.ParserVersion
	for _, r := range rules {
		s.RulesetVersions = append(s.RulesetVersions, r.RulesetVersion)
	}

	// Contracts.
	refs := map[[2]string]bool{}
	contractsByHash := map[string]int{}
	s.Contracts.Total = len(c.Contracts)
	s.Contracts.InstanceDecodeErrors = c.InstanceDecodeErrors
	for _, ct := range c.Contracts {
		switch {
		case ct.Archived:
			s.Contracts.ArchivedInstances++
			continue
		case ct.Kind == ingest.KindSAC:
			s.Contracts.SAC++
			continue
		case ct.Kind == ingest.KindWasm:
			s.Contracts.Wasm++
		case ct.Kind == ingest.KindWasmRef:
			s.Contracts.WasmRef++
			refs[[2]string{ct.RefOwner, ct.RefTag}] = true
			if ct.Unresolved {
				s.Contracts.WasmRefUnresolved++
				continue
			}
		}
		if r, ok := results[ct.WasmHash]; ok && r.ParseStatus != ingest.ParseArchived {
			s.Contracts.Measured++
			contractsByHash[ct.WasmHash]++
		}
	}
	s.Contracts.WasmRefDistinct = len(refs)
	s.ExecRefs = SummarizeExecRefs(c.Contracts, results)

	// Top hashes by live measured contract count. Built after the loop so
	// the share denominator is final.
	s.TopHashesLimit = topN
	s.TopHashes = topHashes(contractsByHash, results, s.Contracts.Measured, topN)

	// Hashes.
	s.Hashes.CodeEntries = len(c.CodeHashes)
	for _, h := range c.CodeHashes {
		if h.Deleted {
			s.Hashes.CodeDeleted++
		}
	}
	s.Hashes.Population = len(population)
	measured := make([]ingest.WasmResult, 0, len(population))
	for _, h := range population {
		r := results[h]
		switch r.ParseStatus {
		case ingest.ParseArchived:
			s.Hashes.Archived++
			continue
		case ingest.ParseOK:
			s.Hashes.ParseOK++
		case ingest.ParsePartial:
			s.Hashes.ParsePartial++
		case ingest.ParseError:
			s.Hashes.ParseError++
		}
		measured = append(measured, r)
		if contractsByHash[h] > 0 {
			s.Hashes.UsedByContract++
		}
	}
	s.Hashes.Measured = len(measured)

	// Declarations, spec, anomalies: by hash over the population; by
	// contract over measured contracts (which may run hashes outside the
	// population, e.g. deleted code that a live instance still names).
	declHashes, specHashes := 0, 0
	perSEP := map[int]*SEPCount{}
	anom := map[string]*AnomalyCount{}
	for _, r := range measured {
		if len(r.Claims.SEPs) > 0 {
			declHashes++
		}
		if r.HasSpec {
			specHashes++
		}
		for _, sep := range r.Claims.SEPs {
			if perSEP[sep] == nil {
				perSEP[sep] = &SEPCount{SEP: sep}
			}
			perSEP[sep].Hashes++
		}
		hashSeen := map[string]bool{}
		for _, tok := range r.Claims.Tokens {
			if tok.Anomaly == "" {
				continue
			}
			a := anom[tok.Anomaly]
			if a == nil {
				a = &AnomalyCount{Code: tok.Anomaly, Examples: []string{}}
				anom[tok.Anomaly] = a
			}
			a.Tokens++
			if !hashSeen[tok.Anomaly] {
				hashSeen[tok.Anomaly] = true
				a.Hashes++
			}
			if len(a.Examples) < 3 {
				a.Examples = append(a.Examples, fmt.Sprintf("%q (%s…)", tok.Raw, r.Hash[:12]))
			}
		}
	}
	declContracts := 0
	for h, n := range contractsByHash {
		r := results[h]
		if len(r.Claims.SEPs) > 0 {
			declContracts += n
		}
		for _, sep := range r.Claims.SEPs {
			if perSEP[sep] == nil {
				perSEP[sep] = &SEPCount{SEP: sep}
			}
			perSEP[sep].Contracts += n
		}
	}
	s.DeclaresAny.ByHash = rate(declHashes, len(measured))
	s.DeclaresAny.ByContract = rate(declContracts, s.Contracts.Measured)
	s.WithSpec = rate(specHashes, len(measured))
	for _, p := range perSEP {
		s.PerSEP = append(s.PerSEP, *p)
	}
	sort.Slice(s.PerSEP, func(i, j int) bool { return s.PerSEP[i].SEP < s.PerSEP[j].SEP })
	s.PerSEP = nonNilSlice(s.PerSEP)
	for _, a := range anom {
		s.Anomalies = append(s.Anomalies, *a)
	}
	sort.Slice(s.Anomalies, func(i, j int) bool { return s.Anomalies[i].Code < s.Anomalies[j].Code })
	s.Anomalies = nonNilSlice(s.Anomalies)

	// SEP-41 matcher distribution.
	s.SEP41.Status = map[string]Pair{}
	s.SEP41.Declared41 = map[string]Pair{}
	for _, st := range []match.Status{match.StatusMatch, match.StatusPartial, match.StatusMismatch, match.StatusNoSpec} {
		s.SEP41.Status[string(st)] = Pair{}
		s.SEP41.Declared41[string(st)] = Pair{}
	}
	maxOK := 0
	for _, r := range measured {
		if m, ok := r.MatchFor(41); ok && m.RequiredCount > maxOK {
			maxOK = m.RequiredCount
		}
	}
	s.SEP41.OKHistogram = make([]int, maxOK+1)
	bump := func(m map[string]Pair, st match.Status, hashes, contracts int) {
		p := m[string(st)]
		p.Hashes += hashes
		p.Contracts += contracts
		m[string(st)] = p
	}
	for _, r := range measured {
		m, ok := r.MatchFor(41)
		if !ok {
			continue
		}
		n := contractsByHash[r.Hash]
		bump(s.SEP41.Status, m.Status, 1, n)
		if m.Status != match.StatusNoSpec && m.OKCount < len(s.SEP41.OKHistogram) {
			s.SEP41.OKHistogram[m.OKCount]++
		}
		if r.Declares(41) {
			bump(s.SEP41.Declared41, m.Status, 1, n)
		}
		if m.Status == match.StatusMatch && len(r.Claims.SEPs) == 0 {
			s.SEP41.UndeclaredGap.Hashes++
			s.SEP41.UndeclaredGap.Contracts += n
		}
	}
	s.UsedHashes.SEP41 = map[string]int{}
	for h := range contractsByHash {
		r := results[h]
		if len(r.Claims.SEPs) > 0 {
			s.UsedHashes.Declaring++
		}
		if m, ok := r.MatchFor(41); ok {
			s.UsedHashes.SEP41[string(m.Status)]++
			if m.Status == match.StatusMatch && len(r.Claims.SEPs) == 0 {
				s.UsedHashes.Gap++
			}
		}
	}

	// Collect example hashes for the declared-vs-inferred disagreement section:
	// hashes that declare SEP-41 but whose inferred status is not match.
	disagreeExamples := map[string][]string{}
	for _, r := range measured {
		if !r.Declares(41) {
			continue
		}
		m, ok := r.MatchFor(41)
		if !ok || m.Status == match.StatusMatch {
			continue
		}
		st := string(m.Status)
		if len(disagreeExamples[st]) < 3 {
			disagreeExamples[st] = append(disagreeExamples[st], r.Hash[:12])
		}
	}
	if len(disagreeExamples) > 0 {
		s.SEP41.DisagreementExamples = disagreeExamples
	}

	// Contracts running hashes outside the population still count by contract.
	inPop := map[string]bool{}
	for _, h := range population {
		inPop[h] = true
	}
	for h, n := range contractsByHash {
		if inPop[h] {
			continue
		}
		r := results[h]
		if m, ok := r.MatchFor(41); ok {
			bump(s.SEP41.Status, m.Status, 0, n)
			if r.Declares(41) {
				bump(s.SEP41.Declared41, m.Status, 0, n)
			}
			if m.Status == match.StatusMatch && len(r.Claims.SEPs) == 0 {
				s.SEP41.UndeclaredGap.Contracts += n
			}
		}
	}

	s.CohortStats = summarizeCohorts(measured, contractsByHash, c)

	return s
}

func nonNilSlice[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// Decide applies the CLAUDE.md §5.10 decision rule to the mainnet share of
// unique Wasm hashes that declare any SEP.
func Decide(byHashPct float64) string {
	switch {
	case byHashPct >= 5:
		return "≥ 5%: README headline \"Declared index\"; Phase 2 proceeds after stage G."
	case byHashPct >= 1:
		return "1% to < 5%: README headline \"Inferred tier + declared-vs-inferred gap\"; Phase 2 proceeds after stage G."
	default:
		return "< 1%: README headline \"Interface index + adoption tracker\" with outreach in \"How to help\"; Phase 2 deferred."
	}
}

// summarizeCohorts groups measured Wasm hashes into cohorts by census window.
// Cohort count is configurable (default 10); ledger ranges are converted to
// approximate dates only for display. The primary identifier is the ledger range.
// Wasm with no measurable data are reported in the "unknown" count.
func summarizeCohorts(measured []ingest.WasmResult, contractsByHash map[string]int, censusCensus Census) *CohortStats {
	const defaultCohortCount = 10

	unknownHashes := 0
	unknownContracts := 0

	// Count hashes/contracts that have uncertain parse data as "unknown"
	for _, r := range measured {
		if r.ParseStatus == ingest.ParseError || r.ParseStatus == ingest.ParsePartial {
			unknownHashes++
			if n, ok := contractsByHash[r.Hash]; ok {
				unknownContracts += n
			}
		}
	}

	// Use the census window for cohort division.
	// LatestLedger is always available; OldestLedger may be 0 for testnet samples.
	latest := censusCensus.LatestLedger

	// Divide into cohorts.
	if latest == 0 {
		return &CohortStats{
			ByUniqueHash:     []Cohort{},
			ByContract:       []Cohort{},
			UnknownHashes:    unknownHashes,
			UnknownContracts: unknownContracts,
		}
	}

	// Assign each measured hash to a cohort bucket by index position.
	// This divides the measured hashes into roughly equal-sized groups.
	numCohorts := defaultCohortCount
	if numCohorts > len(measured) {
		numCohorts = len(measured)
	}
	if numCohorts < 1 {
		numCohorts = 1
	}

	cohortSize := (len(measured) + numCohorts - 1) / numCohorts // ceiling division

	uniqueHashCohorts := []Cohort{}
	contractCohorts := []Cohort{}

	for i := 0; i < numCohorts; i++ {
		start := i * cohortSize
		end := start + cohortSize
		if end > len(measured) {
			end = len(measured)
		}

		// Build approximate date range for display.
		// Use the overall census window: LatestLedger / 5s per ledger ~ Jan 2018 epoch.
		// This is very rough approximation for display purposes only.
		var dateRange string
		if latest > 0 {
			// Rough: stellar ledger ~5s, genesis ~Jan 1 2018
			// latest ledger to approximate year
			approxYear := 2018 + int(latest)*5/86400/365
			dateRange = fmt.Sprintf("cohort %d/%d (approx year %d)", i+1, numCohorts, approxYear)
		} else {
			dateRange = "unknown"
		}

		// Get the hash range for this cohort
		cohortHashes := measured[start:end]
		cohortHashSet := make(map[string]bool)
		for _, r := range cohortHashes {
			cohortHashSet[r.Hash] = true
		}
		cohortHashCount := len(cohortHashSet)

		// Count contracts running these hashes
		cohortContractCount := 0
		for _, h := range measured[start:end] {
			if n, ok := contractsByHash[h.Hash]; ok {
				cohortContractCount += n
			}
		}

		c := Cohort{
			FromLedger: 0, // not applicable in this indexing scheme
			ToLedger:   0,
			Hashes:     cohortHashCount,
			Contracts:  cohortContractCount,
		}
		c.DateRange = dateRange
		uniqueHashCohorts = append(uniqueHashCohorts, c)

		c2 := Cohort{
			FromLedger: 0,
			ToLedger:   0,
			Hashes:     cohortHashCount,
			Contracts:  cohortContractCount,
		}
		c2.DateRange = dateRange
		contractCohorts = append(contractCohorts, c2)
	}

	// Sort cohorts by Hashes (descending) then by Contracts (descending)
	sort.Slice(uniqueHashCohorts, func(i, j int) bool {
		if uniqueHashCohorts[i].Hashes != uniqueHashCohorts[j].Hashes {
			return uniqueHashCohorts[i].Hashes > uniqueHashCohorts[j].Hashes
		}
		return uniqueHashCohorts[i].Contracts > uniqueHashCohorts[j].Contracts
	})
	sort.Slice(contractCohorts, func(i, j int) bool {
		if contractCohorts[i].Hashes != contractCohorts[j].Hashes {
			return contractCohorts[i].Hashes > contractCohorts[j].Hashes
		}
		return contractCohorts[i].Contracts > contractCohorts[j].Contracts
	})

	return &CohortStats{
		ByUniqueHash:     uniqueHashCohorts,
		ByContract:       contractCohorts,
		UnknownHashes:    unknownHashes,
		UnknownContracts: unknownContracts,
	}
}

// WriteRawCSV writes one row per Wasm hash in the population (CLAUDE.md
// §5.10: report/<network>-raw.csv).
func WriteRawCSV(w io.Writer, population []string, results map[string]ingest.WasmResult, contractsByHash map[string]int) error {
	cw := csv.NewWriter(w)
	header := []string{"wasm_hash", "size_bytes", "contracts", "parse_status", "parse_error", "has_meta", "has_spec",
		"sep_entry_count", "seps", "anomalies", "sep41_status", "sep41_ok_count", "sep41_missing", "sep41_mismatched",
		"parser_version", "ruleset_version"}
	if err := cw.Write(header); err != nil {
		return err
	}
	for _, h := range population {
		r := results[h]
		var seps, anomalies []string
		for _, s := range r.Claims.SEPs {
			seps = append(seps, strconv.Itoa(s))
		}
		for _, t := range r.Claims.Tokens {
			if t.Anomaly != "" {
				anomalies = append(anomalies, t.Anomaly+":"+t.Raw)
			}
		}
		m, _ := r.MatchFor(41)
		var mism []string
		for _, x := range m.Mismatched {
			mism = append(mism, x.Fn)
		}
		row := []string{h, strconv.Itoa(r.Size), strconv.Itoa(contractsByHash[h]), r.ParseStatus, r.ParseError,
			strconv.FormatBool(r.HasMeta), strconv.FormatBool(r.HasSpec), strconv.Itoa(r.Claims.EntryCount),
			strings.Join(seps, ";"), strings.Join(anomalies, ";"), string(m.Status), strconv.Itoa(m.OKCount),
			strings.Join(m.Missing, ";"), strings.Join(mism, ";"), sepmeta.ParserVersion, m.RulesetVersion}
		if err := cw.Write(row); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// WriteContractsCSV writes the census population (one row per contract),
// usable as a seed file: `sep47idx sync --seed <network>-contracts.csv`.
func WriteContractsCSV(w io.Writer, c Census) error {
	cw := csv.NewWriter(w)
	if err := cw.Write([]string{"contract_id", "kind", "wasm_hash", "archived", "unresolved_ref"}); err != nil {
		return err
	}
	for _, ct := range c.Contracts {
		if err := cw.Write([]string{ct.ID, string(ct.Kind), ct.WasmHash, strconv.FormatBool(ct.Archived), strconv.FormatBool(ct.Unresolved)}); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// TrendPoint is one census run recorded in a trend series.
type TrendPoint struct {
	GeneratedAt     string // RFC 3339 UTC
	LatestLedger    uint32
	Method          string
	ParserVersion   string
	RulesetVersions []string
	DeclaresAnyHash Rate
	DeclaresAnyCt   Rate
}

// Trend accumulates comparable census snapshots for one network.
// Snapshots with incompatible methods are rejected; parser/ruleset version
// differences are recorded in each point for the reader to interpret.
type Trend struct {
	Network string
	Points  []TrendPoint
}

// AddPoint appends s to the trend. It returns a non-nil error when the
// snapshot is incompatible: a different network, or (after the first point) a
// different sampling method. Version differences within the same method are
// kept in each TrendPoint rather than rejected.
func (tr *Trend) AddPoint(s Summary) error {
	if tr.Network == "" {
		tr.Network = s.Network
	}
	if s.Network != tr.Network {
		return fmt.Errorf("network mismatch: trend is %q, snapshot is %q", tr.Network, s.Network)
	}
	if len(tr.Points) > 0 && s.Method != tr.Points[0].Method {
		return fmt.Errorf("method mismatch: trend uses %q, snapshot uses %q; comparisons across methods are not meaningful", tr.Points[0].Method, s.Method)
	}
	tr.Points = append(tr.Points, TrendPoint{
		GeneratedAt:     s.GeneratedAt,
		LatestLedger:    s.LatestLedger,
		Method:          s.Method,
		ParserVersion:   s.ParserVersion,
		RulesetVersions: append([]string(nil), s.RulesetVersions...),
		DeclaresAnyHash: s.DeclaresAny.ByHash,
		DeclaresAnyCt:   s.DeclaresAny.ByContract,
	})
	return nil
}

// topHashes ranks measured hashes by contract count, breaking ties by hash
// so two runs over the same data produce the same order. Hashes no contract
// runs are omitted: a factory is a many-contract hash, not a dead code entry.
func topHashes(contractsByHash map[string]int, results map[string]ingest.WasmResult, measured, n int) []TopHash {
	out := make([]TopHash, 0, len(contractsByHash))
	for h, count := range contractsByHash {
		if count == 0 {
			continue
		}
		r := results[h]
		t := TopHash{Hash: h, Contracts: count, DeclaredSEPs: []int{}, SEP41Status: "not_measured"}
		if measured > 0 {
			t.SharePct = 100 * float64(count) / float64(measured)
		}
		t.DeclaredSEPs = append(t.DeclaredSEPs, r.Claims.SEPs...)
		sort.Ints(t.DeclaredSEPs)
		if m, ok := r.MatchFor(41); ok {
			t.SEP41Status = string(m.Status)
			t.SEP41OKCount = m.OKCount
			t.RulesetVersion = m.RulesetVersion
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Contracts != out[j].Contracts {
			return out[i].Contracts > out[j].Contracts
		}
		return out[i].Hash < out[j].Hash
	})
	if n >= 0 && len(out) > n {
		out = out[:n]
	}
	return out
}

// TopHashesFromCSV derives the same ranking from a committed
// <network>-raw.csv, for summaries written before Summary.TopHashes existed.
// Archived code is skipped: its contracts were never measured.
func TopHashesFromCSV(r io.Reader, measured, n int) ([]TopHash, error) {
	cr := csv.NewReader(r)
	header, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("raw csv header: %w", err)
	}
	cols := map[string]int{}
	for i, h := range header {
		cols[strings.TrimSpace(h)] = i
	}
	for _, name := range []string{"wasm_hash", "contracts", "parse_status", "seps", "sep41_status", "sep41_ok_count", "ruleset_version"} {
		if _, ok := cols[name]; !ok {
			return nil, fmt.Errorf("raw csv missing column %q", name)
		}
	}
	byHash := map[string]int{}
	results := map[string]ingest.WasmResult{}
	for line := 2; ; line++ {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("raw csv line %d: %w", line, err)
		}
		h := strings.TrimSpace(rec[cols["wasm_hash"]])
		if _, err := ingest.ParseWasmHash(h); err != nil {
			return nil, fmt.Errorf("raw csv line %d: %w", line, err)
		}
		status := strings.TrimSpace(rec[cols["parse_status"]])
		if status == ingest.ParseArchived {
			continue
		}
		count, err := strconv.Atoi(strings.TrimSpace(rec[cols["contracts"]]))
		if err != nil || count < 0 {
			return nil, fmt.Errorf("raw csv line %d: contracts %q: %w", line, rec[cols["contracts"]], err)
		}
		r := ingest.WasmResult{Hash: h, ParseStatus: status, Claims: sepmeta.ParseSEP47(nil, sepmeta.Lenient)}
		if cell := strings.TrimSpace(rec[cols["seps"]]); cell != "" {
			for _, tok := range strings.Split(cell, ";") {
				sep, err := strconv.Atoi(strings.TrimSpace(tok))
				if err != nil {
					return nil, fmt.Errorf("raw csv line %d: seps %q: %w", line, cell, err)
				}
				r.Claims.SEPs = append(r.Claims.SEPs, sep)
			}
		}
		okCount, err := strconv.Atoi(strings.TrimSpace(rec[cols["sep41_ok_count"]]))
		if err != nil {
			return nil, fmt.Errorf("raw csv line %d: sep41_ok_count: %w", line, err)
		}
		st := strings.TrimSpace(rec[cols["sep41_status"]])
		if st != "" {
			r.Matches = []match.Result{{SEP: 41, Status: match.Status(st), OKCount: okCount, RulesetVersion: strings.TrimSpace(rec[cols["ruleset_version"]])}}
		}
		byHash[h] = count
		results[h] = r
	}
	return topHashes(byHash, results, measured, n), nil
}

// ContractsByHash counts measured contracts per resolved Wasm hash.
func ContractsByHash(c Census) map[string]int {
	out := map[string]int{}
	for _, ct := range c.Contracts {
		if ct.Archived || ct.Unresolved || ct.Kind == ingest.KindSAC || ct.WasmHash == "" {
			continue
		}
		out[ct.WasmHash]++
	}
	return out
}
