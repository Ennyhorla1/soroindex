package phase0

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/ingest"
	"github.com/Soroban-CII/soroindex/internal/rpc"
	"github.com/Soroban-CII/soroindex/pkg/sepmeta"
	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/xdr"
)

// coverageSeed fixes every random draw in TestSampleIntervalCoverage, so
// the coverage it measures, and the figures quoted in the testnet Method
// text, are reproducible.
const coverageSeed = 1

// simWidth is the number of ledgers in each simulated stratum.
const simWidth = 50

// simChain is a synthetic retention window for the coverage simulation.
// It is laid out so the sampler's equal ledger strata line up with the
// simulated population strata: stratum s owns ledgers
// [oldest+s*simWidth, oldest+(s+1)*simWidth), and each of its contracts
// first appears in a ledger drawn uniformly from that range. Ledgers are
// built only when the sampler asks for them, so a large population costs
// only the ledgers the sampler actually scans.
type simChain struct {
	*fakeRPC
	tmpl     xdr.LedgerCloseMeta
	byLedger map[uint32][]int // ledger -> indexes of the contracts it touches
	hash     string
}

// simContractID returns a distinct contract strkey for population index i.
func simContractID(i int) string {
	var raw [32]byte
	binary.BigEndian.PutUint32(raw[:4], uint32(i)+1) // #nosec G115 -- test populations are far below 2^32
	s, _ := strkey.Encode(strkey.VersionByteContract, raw[:])
	return s
}

// newSimChain lays out a chain whose stratum s holds sizes[s] contracts.
// It returns the chain and, for each population index, its stratum.
func newSimChain(t *testing.T, sizes []int, rng *rand.Rand) (*simChain, []int) {
	t.Helper()
	const oldest = 1001
	tmpl := realLedger(t)
	// The sampler reads only transaction meta, never the transaction set;
	// the template's real set is most of the cost of decoding a ledger.
	if tmpl.V2.TxSet.V1TxSet != nil {
		tmpl.V2.TxSet.V1TxSet.Phases = nil
	}
	c := &simChain{
		fakeRPC:  &fakeRPC{t: t, oldest: oldest, latest: oldest + uint32(len(sizes))*simWidth - 1}, // #nosec G115 -- a handful of strata
		tmpl:     tmpl,
		byLedger: map[uint32][]int{},
		hash:     hashOf([]byte("coverage-simulation")),
	}
	var stratumOf []int
	for s, size := range sizes {
		for range size {
			seq := oldest + uint32(s)*simWidth + rng.Uint32N(simWidth) // #nosec G115 -- a handful of strata
			c.byLedger[seq] = append(c.byLedger[seq], len(stratumOf))
			stratumOf = append(stratumOf, s)
		}
	}
	return c, stratumOf
}

func (c *simChain) GetLedgers(_ context.Context, r rpc.LedgersRequest) (rpc.LedgersPage, error) {
	page := rpc.LedgersPage{OldestLedger: c.oldest, LatestLedger: c.latest}
	for seq := max(r.StartLedger, c.oldest); seq <= c.latest && len(page.Ledgers) < int(r.Limit); seq++ {
		var cds []xdr.ContractDataEntry
		for _, i := range c.byLedger[seq] {
			cds = append(cds, instanceCD(c.t, simContractID(i), wasmExec(c.hash)))
		}
		page.Ledgers = append(page.Ledgers, ledgerWithInstances(c.t, c.tmpl, seq, cds...))
	}
	return page, nil
}

// coverageScenario is one simulated population.
type coverageScenario struct {
	name   string
	sizes  []int     // contracts per stratum
	rates  []float64 // declare probability per stratum; a single value applies to every stratum
	target int       // SampleConfig.Target
}

func (sc coverageScenario) rate(s int) float64 {
	if len(sc.rates) == 1 {
		return sc.rates[0]
	}
	return sc.rates[s]
}

// coverageResult is what one scenario measured.
type coverageResult struct {
	sampled, population int
	weighted            float64 // share of runs whose StratifiedWilson interval covered the true rate
	unweighted          float64 // the same for Wilson over the pooled sample, the interval used before
}

// coverageReps is the number of declare labelings drawn per scenario. At a
// true coverage of 95% the Monte Carlo standard error is about 0.7 points.
const coverageReps = 1000

// measureCoverage runs the real sampler once over the scenario's chain.
// The sampler's draw depends only on where contracts appear on chain, not
// on whether they declare, so it then draws coverageReps independent
// declare labelings of the population, each contract declaring with its
// stratum's rate. For each labeling it counts whether the 95% interval
// computed from the sample covers the population's true declare rate.
func measureCoverage(t *testing.T, sc coverageScenario, rng *rand.Rand) coverageResult {
	t.Helper()
	chain, stratumOf := newSimChain(t, sc.sizes, rng)
	ids, st, err := SampleTestnet(context.Background(), chain, SampleConfig{Target: sc.target, Strata: len(sc.sizes)},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("SampleTestnet: %v", err)
	}
	index := make(map[string]int, len(stratumOf))
	for i := range stratumOf {
		index[simContractID(i)] = i
	}
	sample := make([]int, len(ids))
	for k, id := range ids {
		i, ok := index[id]
		if !ok {
			t.Fatalf("sampler returned %s, which is not in the population", id)
		}
		sample[k] = i
	}

	// Two Wasm hashes stand in for "declares" and "does not": the real
	// stratumTallies then applies the report's own by-contract rules.
	const declaringHash, silentHash = "declaring", "silent"
	results := map[string]ingest.WasmResult{
		declaringHash: {Hash: declaringHash, ParseStatus: ingest.ParseOK, Claims: sepmeta.SEPClaims{SEPs: []int{41}}},
		silentHash:    {Hash: silentHash, ParseStatus: ingest.ParseOK},
	}
	// Only the sampled contracts' labels are needed one by one; the rest of
	// each stratum only adds to the population total, so its declaring
	// count is drawn directly as a binomial.
	unsampled := make([]int, len(sc.sizes))
	for s, size := range sc.sizes {
		unsampled[s] = size
	}
	for _, i := range sample {
		unsampled[stratumOf[i]]--
	}

	contracts := make([]Contract, len(sample))
	res := coverageResult{sampled: len(sample), population: len(stratumOf)}
	weightedHits, unweightedHits := 0, 0
	for range coverageReps {
		total, n := 0, 0
		for s, rest := range unsampled {
			total += binomial(rng, rest, sc.rate(s))
		}
		for k, i := range sample {
			contracts[k] = Contract{ID: ids[k], Kind: ingest.KindWasm, WasmHash: silentHash}
			if rng.Float64() < sc.rate(stratumOf[i]) {
				contracts[k].WasmHash = declaringHash
				n++
			}
		}
		total += n
		truth := 100 * float64(total) / float64(len(stratumOf))

		tallies, err := stratumTallies(contracts, results, st)
		if err != nil {
			t.Fatalf("stratumTallies: %v", err)
		}
		if _, w := StratifiedWilson(tallies); covers(w, truth) {
			weightedHits++
		}
		if covers(Wilson(n, len(sample)), truth) {
			unweightedHits++
		}
	}
	res.weighted = float64(weightedHits) / coverageReps
	res.unweighted = float64(unweightedHits) / coverageReps
	return res
}

// binomial draws the number of successes in n trials of probability p. It
// jumps from one success to the next with geometrically distributed gaps,
// so its cost grows with the successes, not with n.
func binomial(rng *rand.Rand, n int, p float64) int {
	if p <= 0 || n <= 0 {
		return 0
	}
	if p >= 1 {
		return n
	}
	logq := math.Log1p(-p)
	count := 0
	for i := 0; ; count++ {
		// 1 - Float64() lies in (0, 1], so the logarithm is finite.
		i += int(math.Log(1-rng.Float64())/logq) + 1
		if i > n {
			return count
		}
	}
}

// covers reports whether w contains truth, both in percent, allowing for
// rounding in the percent conversion.
func covers(w Interval, truth float64) bool {
	return w.Low <= truth+1e-9 && truth-1e-9 <= w.High
}

func equalSizes(strata, size int) []int {
	out := make([]int, strata)
	for i := range out {
		out[i] = size
	}
	return out
}

// coverageScenarios are the simulated populations: large populations like
// testnet's, where 2,000 contracts are sampled from many more; small ones,
// sampled and censused; and declare rates near zero, which is the real
// testnet case (0 of 1,775 measured contracts in the 2026-10-07 run).
func coverageScenarios() []coverageScenario {
	growing := make([]int, 20) // strata of 100 .. 2,000 contracts
	spread := make([]float64, 20)
	spreadNearZero := make([]float64, 20)
	for s := range growing {
		growing[s] = 100 * (s + 1)
		spread[s] = 0.002 * float64(s)          // 0% .. 3.8%
		spreadNearZero[s] = 0.0001 * float64(s) // 0% .. 0.19%
	}
	return []coverageScenario{
		{name: "large population, 30% declare", sizes: equalSizes(20, 1000), rates: []float64{0.30}, target: 2000},
		{name: "large population, 1% declare", sizes: equalSizes(20, 1000), rates: []float64{0.01}, target: 2000},
		{name: "large population, 0.1% declare", sizes: equalSizes(20, 1000), rates: []float64{0.001}, target: 2000},
		{name: "large population, 0.02% declare", sizes: equalSizes(20, 1000), rates: []float64{0.0002}, target: 2000},
		{name: "large population, rate spread over unequal strata", sizes: growing, rates: spread, target: 2000},
		{name: "large population, near-zero rates over unequal strata", sizes: growing, rates: spreadNearZero, target: 2000},
		{name: "small population sampled, 5% declare", sizes: equalSizes(10, 60), rates: []float64{0.05}, target: 100},
		{name: "small population sampled, 0.5% declare", sizes: equalSizes(10, 60), rates: []float64{0.005}, target: 200},
		{name: "small population below target, census", sizes: equalSizes(20, 15), rates: []float64{0.01}, target: 2000},
	}
}

// TestSampleIntervalCoverage checks the testnet report's 95% interval by
// simulation: over populations with known declare rates, the interval
// computed from the stratified sample must cover the true rate about 95%
// of the time. It also pins the defect it was written to catch: with the
// rate spread over strata of unequal size, the unweighted pooled interval
// the report used before covers it far less often, because every stratum
// gives the same quota whatever its size.
func TestSampleIntervalCoverage(t *testing.T) {
	// Three Monte Carlo standard errors below 95% at coverageReps runs.
	const minCoverage = 0.95 - 3*0.0069

	rng := rand.New(rand.NewPCG(coverageSeed, coverageSeed)) // #nosec G404 -- a reproducible simulation, not a secret
	low, high := 1.0, 0.0
	var spread coverageResult
	for k, sc := range coverageScenarios() {
		res := measureCoverage(t, sc, rng)
		if k == spreadScenario {
			spread = res
		}
		t.Logf("%-55s sample %4d of %5d: weighted %.3f, unweighted %.3f", sc.name, res.sampled, res.population, res.weighted, res.unweighted)
		t.Run(sc.name, func(t *testing.T) {
			if res.weighted < minCoverage {
				t.Errorf("stratified interval covered the true rate in %.1f%% of %d runs, want at least %.1f%%",
					100*res.weighted, coverageReps, 100*minCoverage)
			}
		})
		low, high = math.Min(low, res.weighted), math.Max(high, res.weighted)
	}

	t.Run("unweighted interval misses a rate spread over unequal strata", func(t *testing.T) {
		if spread.unweighted >= minCoverage {
			t.Errorf("unweighted interval covered %.1f%%; the scenario no longer shows the bias it exists to show", 100*spread.unweighted)
		}
	})

	// The testnet Method text quotes these figures; keep them in step.
	for _, want := range []string{
		fmt.Sprintf("in %.1f%% to %.1f%% of runs", 100*low, 100*high),
		fmt.Sprintf("used before covered it in %.1f%% of runs", 100*spread.unweighted),
	} {
		if !strings.Contains(intervalCoverageNote, want) {
			t.Errorf("intervalCoverageNote does not quote the measured %q:\n%s", want, intervalCoverageNote)
		}
	}
}

// spreadScenario is the index in coverageScenarios of the population whose
// declare rate differs between strata of unequal size.
const spreadScenario = 4

// TestStratifiedWilson pins StratifiedWilson's arithmetic on small cases.
func TestStratifiedWilson(t *testing.T) {
	tests := []struct {
		name     string
		strata   []StratumTally
		wantPct  float64
		wantNeff float64
		wantCI   Interval
	}{
		{
			name:     "equal weights reduce to plain Wilson",
			strata:   []StratumTally{{Declaring: 3, Measured: 5, Weight: 2}, {Declaring: 2, Measured: 5, Weight: 2}},
			wantPct:  50,
			wantNeff: 10,
			wantCI:   Wilson(5, 10),
		},
		{
			// 1 of 10 in a stratum standing for 9 contracts each, 9 of 10
			// in one standing for 1: (1*9 + 9*1) / (10*9 + 10*1) = 18%.
			// Kish: (100)^2 / (10*81 + 10*1) = 10000/820.
			name:     "unequal weights move the rate and shrink the effective size",
			strata:   []StratumTally{{Declaring: 1, Measured: 10, Weight: 9}, {Declaring: 9, Measured: 10, Weight: 1}},
			wantPct:  18,
			wantNeff: 10000.0 / 820,
			wantCI:   wilson(0.18, 10000.0/820),
		},
		{
			name:     "a stratum with no measured contracts is ignored",
			strata:   []StratumTally{{Declaring: 0, Measured: 0, Weight: 50}, {Declaring: 0, Measured: 20, Weight: 1}},
			wantPct:  0,
			wantNeff: 20,
			wantCI:   Wilson(0, 20),
		},
		{
			name:   "nothing measured gives the uninformative interval",
			strata: []StratumTally{{Measured: 0, Weight: 1}},
			wantCI: Interval{0, 100},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rate, ci := StratifiedWilson(tt.strata)
			if math.Abs(rate.Pct-tt.wantPct) > 1e-9 || math.Abs(rate.EffectiveN-tt.wantNeff) > 1e-9 {
				t.Errorf("rate = %+v, want pct %v effective_n %v", rate, tt.wantPct, tt.wantNeff)
			}
			if math.Abs(ci.Low-tt.wantCI.Low) > 1e-9 || math.Abs(ci.High-tt.wantCI.High) > 1e-9 {
				t.Errorf("interval = %+v, want %+v", ci, tt.wantCI)
			}
		})
	}
}

// TestStratumWeights pins how SampleTestnet's per-stratum ledger counts
// become weights.
func TestStratumWeights(t *testing.T) {
	tests := []struct {
		name string
		st   SampleStats
		want []float64
	}{
		{
			// Stratum 0 was read to its end and everything it touched was
			// taken. Stratum 1 touched 8 new contracts in 2 of its 10
			// ledgers, an estimated 40, and gave 5 of them: 8 each.
			name: "a stratum scanned to its end weighs 1 and a partly scanned one its estimated population per contract",
			st: SampleStats{PerStratum: []int{3, 5}, PerStratumScanned: []int{10, 2}, PerStratumLedgers: []int{10, 10},
				PerStratumEncountered: []int{3, 8}},
			want: []float64{1, 8},
		},
		{
			name: "an unscanned stratum weighs 0",
			st:   SampleStats{PerStratum: []int{0}, PerStratumScanned: []int{0}, PerStratumLedgers: []int{10}, PerStratumEncountered: []int{0}},
			want: []float64{0},
		},
		{
			// The ledgers after a retention gap are all that is left of the
			// stratum, so only they are scaled up to.
			name: "a stratum cut short by retention scales to its retained ledgers",
			st:   SampleStats{PerStratum: []int{2}, PerStratumScanned: []int{2}, PerStratumLedgers: []int{4}, PerStratumEncountered: []int{4}},
			want: []float64{4},
		},
		{
			name: "a summary recorded before the ledger counts has no weights",
			st:   SampleStats{PerStratum: []int{3, 5}},
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.st.StratumWeights()
			if len(got) != len(tt.want) || (got == nil) != (tt.want == nil) {
				t.Fatalf("StratumWeights() = %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("StratumWeights()[%d] = %v, want %v", i, got[i], tt.want[i])
				}
			}
		})
	}
}
