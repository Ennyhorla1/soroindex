// Command loadtest replays a request mix against a running `sep47idx serve`
// and reports p50, p95 and p99 per route, so a performance claim about the
// API can be measured again by anyone. It needs nothing beyond the standard
// library.
//
// It is meant for the large synthetic database that `make loadtest` builds
// (docs/query-benchmark.md), but it reads whatever index it is pointed at:
// before the timed run it pages /v1/contracts to learn real contract IDs,
// Wasm hashes and page cursors, then draws every request from those.
//
//	go run ./scripts/loadtest -url http://127.0.0.1:8080 -duration 30s -concurrency 8
//
// Exit status: 0 when the run finished and every target held, 1 when a
// request failed or a target was missed, 2 for bad flags or an index that
// could not be sampled.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// pools are the real values requests are built from.
type pools struct {
	contracts []string
	hashes    []string
	cursors   []string
}

// route is one kind of request. build returns the path and query for the
// next request of this kind.
type route struct {
	name   string
	weight int // in the default mix
	build  func(r *rand.Rand, p *pools) string
}

func pick(r *rand.Rand, s []string) string { return s[r.Intn(len(s))] }

// withCursor appends a random page cursor, so catalog pages start
// mid-keyspace like a client that is paging, not always at the first page.
func withCursor(r *rand.Rand, p *pools, q string) string {
	q += "&limit=50"
	if len(p.cursors) > 0 {
		q += "&cursor=" + url.QueryEscape(pick(r, p.cursors))
	}
	return "/v1/contracts?" + q
}

// routes is the request mix: what the public API is asked, most often the
// SEP-41 catalog and single contracts, rarely the aggregate endpoints. The
// weights are the default; -mix overrides them.
var routes = []route{
	{"contracts", 10, func(r *rand.Rand, p *pools) string { return withCursor(r, p, "tier=declared") }},
	{"implements", 30, func(r *rand.Rand, p *pools) string { return withCursor(r, p, "implements=41") }},
	{"implements_and", 5, func(r *rand.Rand, p *pools) string { return withCursor(r, p, "implements=41,42") }},
	{"implements_any", 5, func(r *rand.Rand, p *pools) string { return withCursor(r, p, "implements_any=41,951") }},
	{"inferred", 10, func(r *rand.Rand, p *pools) string { return withCursor(r, p, "tier=inferred&implements=41") }},
	{"contract", 20, func(r *rand.Rand, p *pools) string { return "/v1/contracts/" + pick(r, p.contracts) }},
	{"history", 8, func(r *rand.Rand, p *pools) string { return "/v1/contracts/" + pick(r, p.contracts) + "/history" }},
	{"wasm", 10, func(r *rand.Rand, p *pools) string { return "/v1/wasm/" + pick(r, p.hashes) }},
	{"seps", 1, func(*rand.Rand, *pools) string { return "/v1/seps" }},
	{"stats", 1, func(*rand.Rand, *pools) string { return "/v1/stats" }},
}

// parseMix turns "implements=40,contract=10" into route weights. An empty
// string is the default mix. A route that is left out gets weight 0; a weight
// of 0 drops it.
func parseMix(s string) (map[string]int, error) {
	mix := map[string]int{}
	if strings.TrimSpace(s) == "" {
		for _, r := range routes {
			mix[r.name] = r.weight
		}
		return mix, nil
	}
	known := map[string]bool{}
	for _, r := range routes {
		known[r.name] = true
	}
	for _, part := range strings.Split(s, ",") {
		name, w, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || !known[name] {
			return nil, fmt.Errorf("-mix entry %q: want name=weight with a name from -list", part)
		}
		n, err := strconv.Atoi(w)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("-mix entry %q: weight must be a non-negative integer", part)
		}
		mix[name] = n
	}
	total := 0
	for _, w := range mix {
		total += w
	}
	if total == 0 {
		return nil, errors.New("-mix: every weight is 0")
	}
	return mix, nil
}

// config is everything a run needs; run fills it from flags.
type config struct {
	baseURL     string
	duration    time.Duration
	warmup      time.Duration
	concurrency int
	timeout     time.Duration
	seed        int64
	mix         map[string]int
	sample      int
	hardware    string
	commit      string
}

// sample is one finished request.
type sample struct {
	route string
	dur   time.Duration
	err   bool
}

// routeStats is the summary line of one route.
type routeStats struct {
	Route    string  `json:"route"`
	Weight   int     `json:"weight"`
	Requests int     `json:"requests"`
	Errors   int     `json:"errors"`
	RPS      float64 `json:"requests_per_second"`
	P50      float64 `json:"p50_ms"`
	P95      float64 `json:"p95_ms"`
	P99      float64 `json:"p99_ms"`
	Max      float64 `json:"max_ms"`
}

// report is what a run prints with -json, and what the text table is built from.
type report struct {
	Date        string       `json:"date"`
	URL         string       `json:"url"`
	Commit      string       `json:"commit"`
	Go          string       `json:"go"`
	OS          string       `json:"os"`
	Arch        string       `json:"arch"`
	CPUs        int          `json:"cpus"`
	Hardware    string       `json:"hardware"`
	Duration    string       `json:"duration"`
	Warmup      string       `json:"warmup"`
	Concurrency int          `json:"concurrency"`
	Seed        int64        `json:"seed"`
	Sampled     sampled      `json:"sampled"`
	Routes      []routeStats `json:"routes"`
	Total       routeStats   `json:"total"`
	Violations  []string     `json:"target_violations,omitempty"`
}

type sampled struct {
	Contracts int `json:"contracts"`
	Hashes    int `json:"wasm_hashes"`
	Cursors   int `json:"cursors"`
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("loadtest", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfg := config{}
	fs.StringVar(&cfg.baseURL, "url", "http://127.0.0.1:8080", "base URL of the running server")
	fs.DurationVar(&cfg.duration, "duration", 30*time.Second, "length of the timed run")
	fs.DurationVar(&cfg.warmup, "warmup", 5*time.Second, "unmeasured run before the timed one, for caches")
	fs.IntVar(&cfg.concurrency, "concurrency", 8, "simultaneous requests")
	fs.DurationVar(&cfg.timeout, "timeout", 30*time.Second, "per-request timeout; a request that exceeds it counts as an error")
	fs.Int64Var(&cfg.seed, "seed", 1, "seed of the request sequence; the same seed against the same index sends the same requests")
	mixFlag := fs.String("mix", "", "route weights, name=weight,... (default: the built-in mix; -list shows it)")
	fs.IntVar(&cfg.sample, "sample", 20, "pages of /v1/contracts read before the run to learn real IDs, hashes and cursors")
	fs.StringVar(&cfg.hardware, "hardware", "", "text describing the machine that runs the server, copied into the report")
	fs.StringVar(&cfg.commit, "commit", "", "commit of the server under test (default: git rev-parse HEAD of the current directory)")
	asJSON := fs.Bool("json", false, "print the report as JSON")
	targets := fs.String("targets", "", "JSON file {\"route\": p95_ms}; exit 1 when a route's p95 is above its target or any request failed")
	list := fs.Bool("list", false, "print the routes and their default weights, then exit")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *list {
		for _, r := range routes {
			_, _ = fmt.Fprintf(stdout, "%-15s %d\n", r.name, r.weight)
		}
		return 0
	}
	usage := func(format string, a ...any) int {
		_, _ = fmt.Fprintf(stderr, "loadtest: "+format+"\n", a...)
		return 2
	}
	if cfg.concurrency < 1 || cfg.concurrency > 1024 || cfg.duration <= 0 || cfg.warmup < 0 || cfg.timeout <= 0 || cfg.sample < 1 {
		return usage("-concurrency must be 1..1024, -duration and -timeout positive, -warmup not negative, -sample at least 1")
	}
	u, err := url.Parse(cfg.baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return usage("-url must be an http or https URL")
	}
	cfg.baseURL = strings.TrimRight(cfg.baseURL, "/")
	if cfg.mix, err = parseMix(*mixFlag); err != nil {
		return usage("%v", err)
	}
	var limits map[string]float64
	if *targets != "" {
		b, err := os.ReadFile(*targets) // #nosec G304 -- the operator names the targets file
		if err != nil {
			return usage("%v", err)
		}
		if err := json.Unmarshal(b, &limits); err != nil {
			return usage("-targets %s: %v", *targets, err)
		}
	}
	if cfg.commit == "" {
		cfg.commit = gitCommit()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	client := &http.Client{Timeout: cfg.timeout, Transport: &http.Transport{MaxIdleConnsPerHost: cfg.concurrency, MaxConnsPerHost: cfg.concurrency}}
	p, err := samplePools(ctx, client, cfg.baseURL, cfg.sample)
	if err != nil {
		return usage("sampling %s: %v", cfg.baseURL, err)
	}
	if cfg.warmup > 0 {
		_, _ = fmt.Fprintf(stderr, "loadtest: warming up for %s\n", cfg.warmup)
		drive(ctx, client, cfg, p, cfg.warmup, cfg.seed+1)
	}
	_, _ = fmt.Fprintf(stderr, "loadtest: measuring for %s at concurrency %d\n", cfg.duration, cfg.concurrency)
	start := time.Now()
	samples := drive(ctx, client, cfg, p, cfg.duration, cfg.seed)
	elapsed := time.Since(start)
	if ctx.Err() != nil {
		return usage("interrupted; no report")
	}

	rep := summarize(cfg, p, samples, elapsed)
	rep.Violations = checkTargets(rep, limits)
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return usage("%v", err)
		}
	} else {
		writeTable(stdout, rep)
	}
	if rep.Total.Errors > 0 || len(rep.Violations) > 0 {
		return 1
	}
	return 0
}

// get fetches one path and drains the body, so the time includes reading the
// whole response, as a client would.
func get(ctx context.Context, c *http.Client, base, path string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return 0, nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	return resp.StatusCode, b, err
}

// samplePools pages the catalog to collect real values. It fails when the
// index has no contracts, since there is then nothing to ask about.
func samplePools(ctx context.Context, c *http.Client, base string, pages int) (*pools, error) {
	p := &pools{}
	seenHash := map[string]bool{}
	cursor := ""
	for i := 0; i < pages; i++ {
		path := "/v1/contracts?limit=500"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
			p.cursors = append(p.cursors, cursor)
		}
		status, body, err := get(ctx, c, base, path)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("GET %s: HTTP %d: %.200s", path, status, body)
		}
		var page struct {
			Contracts []struct {
				ID       string  `json:"contract_id"`
				WasmHash *string `json:"wasm_hash"`
			} `json:"contracts"`
			NextCursor *string `json:"next_cursor"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("GET %s: %w", path, err)
		}
		for _, ct := range page.Contracts {
			p.contracts = append(p.contracts, ct.ID)
			if ct.WasmHash != nil && !seenHash[*ct.WasmHash] {
				seenHash[*ct.WasmHash] = true
				p.hashes = append(p.hashes, *ct.WasmHash)
			}
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			break
		}
		cursor = *page.NextCursor
	}
	if len(p.contracts) == 0 || len(p.hashes) == 0 {
		return nil, errors.New("the index returned no contracts with a Wasm hash; seed it or point -url at the benchmark database")
	}
	return p, nil
}

// weighted is the cumulative table a worker draws routes from.
type weighted struct {
	routes []route
	cum    []int
}

func newWeighted(mix map[string]int) weighted {
	var w weighted
	total := 0
	for _, r := range routes {
		if mix[r.name] > 0 {
			total += mix[r.name]
			w.routes = append(w.routes, r)
			w.cum = append(w.cum, total)
		}
	}
	return w
}

func (w weighted) pick(r *rand.Rand) route {
	n := r.Intn(w.cum[len(w.cum)-1])
	return w.routes[sort.SearchInts(w.cum, n+1)]
}

// drive runs concurrency workers for d and returns every request's timing.
// Each worker has its own random source seeded from seed and its number, so a
// run does not depend on goroutine scheduling for what it asks.
func drive(ctx context.Context, c *http.Client, cfg config, p *pools, d time.Duration, seed int64) []sample {
	w := newWeighted(cfg.mix)
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	var mu sync.Mutex
	var all []sample
	var wg sync.WaitGroup
	for i := 0; i < cfg.concurrency; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			r := rand.New(rand.NewSource(seed*1000003 + int64(worker))) // #nosec G404 -- the sequence must be reproducible, not secret
			var local []sample
			for ctx.Err() == nil {
				rt := w.pick(r)
				t0 := time.Now()
				status, _, err := get(ctx, c, cfg.baseURL, rt.build(r, p))
				dur := time.Since(t0)
				if ctx.Err() != nil {
					break // the run ended mid-request; do not count the cut-off one
				}
				local = append(local, sample{route: rt.name, dur: dur, err: err != nil || status != http.StatusOK})
			}
			mu.Lock()
			all = append(all, local...)
			mu.Unlock()
		}(i)
	}
	wg.Wait()
	return all
}

// percentile reads p (0..100) from sorted durations, in milliseconds. It uses
// the nearest rank below, like the store benchmark in docs/query-benchmark.md.
func percentile(sorted []time.Duration, p int) float64 {
	if len(sorted) == 0 {
		return 0
	}
	return float64(sorted[(len(sorted)-1)*p/100]) / float64(time.Millisecond)
}

func stats(name string, weight int, ds []time.Duration, errs int, elapsed time.Duration) routeStats {
	sorted := append([]time.Duration(nil), ds...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	s := routeStats{Route: name, Weight: weight, Requests: len(ds), Errors: errs,
		P50: percentile(sorted, 50), P95: percentile(sorted, 95), P99: percentile(sorted, 99), Max: percentile(sorted, 100)}
	if elapsed > 0 {
		s.RPS = float64(len(ds)) / elapsed.Seconds()
	}
	return s
}

func summarize(cfg config, p *pools, samples []sample, elapsed time.Duration) report {
	rep := report{Date: time.Now().UTC().Format("2006-01-02"), URL: cfg.baseURL, Commit: cfg.commit, Go: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH,
		CPUs: runtime.NumCPU(), Hardware: cfg.hardware, Duration: cfg.duration.String(), Warmup: cfg.warmup.String(), Concurrency: cfg.concurrency, Seed: cfg.seed,
		Sampled: sampled{Contracts: len(p.contracts), Hashes: len(p.hashes), Cursors: len(p.cursors)}}
	byRoute := map[string][]time.Duration{}
	errsByRoute := map[string]int{}
	var all []time.Duration
	totalErrs := 0
	for _, s := range samples {
		byRoute[s.route] = append(byRoute[s.route], s.dur)
		all = append(all, s.dur)
		if s.err {
			errsByRoute[s.route]++
			totalErrs++
		}
	}
	for _, r := range routes {
		if cfg.mix[r.name] == 0 {
			continue
		}
		rep.Routes = append(rep.Routes, stats(r.name, cfg.mix[r.name], byRoute[r.name], errsByRoute[r.name], elapsed))
	}
	rep.Total = stats("all", 0, all, totalErrs, elapsed)
	return rep
}

// checkTargets lists every route whose p95 is above its target. A target for
// a route that was not run is a violation too: it would otherwise pass by
// being absent.
func checkTargets(rep report, limits map[string]float64) []string {
	var out []string
	byName := map[string]routeStats{}
	for _, r := range rep.Routes {
		byName[r.Route] = r
	}
	names := make([]string, 0, len(limits))
	for n := range limits {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		r, ok := byName[n]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("%s: has a target but was not in the mix", n))
		case r.Requests == 0:
			out = append(out, fmt.Sprintf("%s: no request completed", n))
		case r.P95 > limits[n]:
			out = append(out, fmt.Sprintf("%s: p95 %.2f ms is above the %.2f ms target", n, r.P95, limits[n]))
		}
	}
	return out
}

func writeTable(w io.Writer, rep report) {
	p := func(format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
	p("date %s, commit %s, %s %s/%s, client %d CPUs\n", rep.Date, rep.Commit, rep.Go, rep.OS, rep.Arch, rep.CPUs)
	if rep.Hardware != "" {
		p("server hardware: %s\n", rep.Hardware)
	}
	p("%s at concurrency %d after %s warm-up, seed %d; sampled %d contracts, %d Wasm hashes, %d cursors\n\n",
		rep.Duration, rep.Concurrency, rep.Warmup, rep.Seed, rep.Sampled.Contracts, rep.Sampled.Hashes, rep.Sampled.Cursors)
	p("%-15s %7s %9s %6s %9s %9s %9s %9s %9s\n", "route", "weight", "requests", "errors", "req/s", "p50 ms", "p95 ms", "p99 ms", "max ms")
	row := func(s routeStats, weight string) {
		p("%-15s %7s %9d %6d %9.1f %9.2f %9.2f %9.2f %9.2f\n", s.Route, weight, s.Requests, s.Errors, s.RPS, s.P50, s.P95, s.P99, s.Max)
	}
	for _, s := range rep.Routes {
		row(s, strconv.Itoa(s.Weight))
	}
	row(rep.Total, "")
	for _, v := range rep.Violations {
		p("TARGET MISSED %s\n", v)
	}
}

// gitCommit names the commit of the working directory, or "unknown".
func gitCommit() string {
	out, err := exec.Command("git", "rev-parse", "--short=10", "HEAD").Output() // #nosec G204 -- fixed command
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(out))
}
