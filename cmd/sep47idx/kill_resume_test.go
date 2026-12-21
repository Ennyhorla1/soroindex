//go:build killresume

package main

// The kill-resume test runs the real binaries: it builds sep47idx and
// scripts/fakerpc, serves a chain with contract activity, and SIGKILLs
// sync at random moments, then restarts it until it finishes. Context
// cancellation (TestCrashMidBatchResumes and friends) is a polite crash;
// this one tests what SQLite's write-ahead log and the per-batch
// transactions guarantee when the process simply stops.
//
// It takes about a minute, so it is kept out of the required test job by
// its build tag and runs in the nightly integration workflow:
//
//	go test -tags killresume -run TestSyncSurvivesSIGKILL -v ./cmd/sep47idx
//	go test -tags killresume -run TestSyncSurvivesSIGKILL -v ./cmd/sep47idx -args -kill-seed=<seed from a failed run>

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/store"
)

var (
	killPoints = flag.Int("kill-points", 50, "least number of SIGKILLs that must land while sync runs")
	killSeed   = flag.Uint64("kill-seed", 0, "seed for the kill times; 0 picks one from the clock")
)

// killScenario is the chain sync indexes: 3,000 ledgers with a round of
// contract changes in every 5th, so every batch of 200 ledgers writes
// Wasm analyses, contracts, version rows and reference updates.
const (
	killLatestLedger = 3000
	killEvery        = 5
	killContracts    = 24
)

// killWasm are the modules the scenario deploys: SEP-41 tokens that match,
// partially match and do not match, a multi-SEP declaration, and SEP-50
// and SEP-56 contracts, so wasm_claims, parse_anomalies and
// interface_matches all get rows.
var killWasm = []string{"token_full_sep", "token_partial", "not_token", "multi_sep", "nft_sep50_v2", "vault_sep56"}

// maxKillsPerRound bounds how often one database is killed before sync is
// let finish, so a round always ends even if kills keep landing early.
const maxKillsPerRound = 12

func TestSyncSurvivesSIGKILL(t *testing.T) {
	seed := *killSeed
	if seed == 0 {
		seed = uint64(time.Now().UnixNano()) // #nosec G115 -- any value is a valid seed
	}
	// Logged before anything can fail, so every failure can be replayed.
	t.Logf("kill seed %d (replay with -args -kill-seed=%d)", seed, seed)
	rng := rand.New(rand.NewPCG(seed, seed^0x5eed))

	dir := t.TempDir()
	sep47idx := goBuild(t, dir, "sep47idx", ".")
	fakerpc := goBuild(t, dir, "fakerpc", "../../scripts/fakerpc")
	url := startFake(t, fakerpc, writeKillScenario(t, dir))

	// The uninterrupted run is the reference, and its duration bounds the
	// kill times.
	refDB := filepath.Join(dir, "reference.db")
	began := time.Now()
	if code, stderr := runSyncProcess(t, sep47idx, dir, refDB, url, 0); code != 0 {
		t.Fatalf("uninterrupted sync exited %d\n%s", code, stderr)
	}
	full := time.Since(began)
	want := dumpTables(t, refDB)
	checkReference(t, want)
	t.Logf("uninterrupted sync took %v", full)

	landed, rounds := 0, 0
	for landed < *killPoints {
		rounds++
		if rounds > 4*(*killPoints) {
			t.Fatalf("only %d of %d kills landed in %d rounds: sync finishes before the kill times; lengthen the chain", landed, *killPoints, rounds-1)
		}
		db := filepath.Join(dir, fmt.Sprintf("round-%03d.db", rounds))
		var kills []time.Duration
		for {
			var after time.Duration
			if len(kills) < maxKillsPerRound {
				// Up to 110% of a full run: restarts that finish before
				// their kill are the runs that complete the round.
				after = time.Duration(rng.Int64N(int64(full)*11/10)) + 1
			}
			code, stderr := runSyncProcess(t, sep47idx, dir, db, url, after)
			if code == killedExit {
				kills = append(kills, after)
				continue
			}
			if code != 0 {
				t.Fatalf("round %d: sync exited %d after kills at %v\n%s", rounds, code, kills, stderr)
			}
			break
		}
		landed += len(kills)
		got := dumpTables(t, db)
		if got != want {
			t.Fatalf("round %d: database after kills at %v differs from the uninterrupted run:\n%s", rounds, kills, firstDifference(want, got))
		}
		t.Logf("round %d: %d kills at %v, database equal to the uninterrupted run", rounds, len(kills), kills)
		if err := os.Remove(db); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("%d kills landed across %d rounds; every final database equals the uninterrupted run", landed, rounds)
}

// goBuild builds one command of this module into dir.
func goBuild(t *testing.T, dir, name, pkg string) string {
	t.Helper()
	out := filepath.Join(dir, name)
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", out, pkg) // #nosec G204 -- fixed packages of this module
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", pkg, err, b)
	}
	return out
}

func writeKillScenario(t *testing.T, dir string) string {
	t.Helper()
	var wasm [][]byte
	for _, name := range killWasm {
		b, err := os.ReadFile(filepath.Join("../../testdata/wasm", name+".wasm")) // #nosec G304 -- fixed fixture names
		if err != nil {
			t.Fatal(err)
		}
		wasm = append(wasm, b)
	}
	sc := map[string]any{
		"description":   "kill-resume chain: contract activity every 5th ledger",
		"latest_ledger": killLatestLedger,
		"protocol":      23,
		"activity":      map[string]any{"every": killEvery, "contracts": killContracts, "wasm": wasm},
	}
	b, err := json.Marshal(sc)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "scenario.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

var listening = regexp.MustCompile(`fakerpc listening on ([0-9.]+:[0-9]+): `)

// startFake runs scripts/fakerpc on a port the system picks and returns
// its URL. One fake serves every run, so rpc_url is the same in every
// database.
func startFake(t *testing.T, bin, scenario string) string {
	t.Helper()
	cmd := exec.Command(bin, "-addr", "127.0.0.1:0", "-scenario", scenario) // #nosec G204 -- binary built above
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill() // the fake has no state worth a clean stop
		_ = cmd.Wait()         // reaps it; the kill makes the error expected
	})
	addr := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			if m := listening.FindStringSubmatch(sc.Text()); m != nil {
				addr <- m[1]
			}
		}
	}()
	select {
	case a := <-addr:
		return "http://" + a
	case <-time.After(30 * time.Second):
		t.Fatal("fakerpc did not report its address within 30s")
		return ""
	}
}

// killedExit is runSyncProcess's code for a run that the kill ended.
const killedExit = -100

// runSyncProcess runs sync to completion, or, with after > 0, SIGKILLs it after
// that long if it is still running. It returns the exit code, or
// killedExit when the kill ended the process, and stderr.
func runSyncProcess(t *testing.T, bin, dir, db, url string, after time.Duration) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "sync", "--json", "--network", "testnet", "--db", db, "--rpc-url", url, "--start-ledger", "1") // #nosec G204 -- binary built above
	cmd.Dir = dir
	cmd.Env = cleanEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	killed := false
	if after > 0 {
		timer := time.AfterFunc(after, func() {
			mu.Lock()
			defer mu.Unlock()
			// On Unix, Kill is SIGKILL. It fails once Wait has reaped
			// the process, which is then not a kill that landed.
			killed = cmd.Process.Kill() == nil
		})
		defer timer.Stop()
	}
	err := cmd.Wait()
	mu.Lock()
	defer mu.Unlock()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("wait for sync: %v", err)
	}
	if ctx.Err() != nil {
		t.Fatalf("sync did not finish within 5 minutes\n%s", stderr.String())
	}
	code := cmd.ProcessState.ExitCode()
	if killed && byKill(code, stderr.String()) {
		return killedExit, stderr.String()
	}
	return code, fmt.Sprintf("(kill landed: %v)\n%s", killed, tail(stderr.String(), 20))
}

// tail returns the last n lines of s.
func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// byKill reports whether an exit status is the kill's rather than sync's
// own. On Unix a signal leaves no exit code (-1). Windows has no signals:
// Kill is TerminateProcess with code 1, which sync also uses for errors,
// so there a run that wrote its --json error object exited on its own.
func byKill(code int, stderr string) bool {
	if runtime.GOOS != "windows" {
		return code == -1
	}
	return code == 1 && !strings.Contains(stderr, `"error":{"code"`)
}

// cleanEnv drops SEP47IDX_* variables, so the integration workflow's
// SEP47IDX_RPC_URL or a developer's settings cannot reach the runs.
func cleanEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "SEP47IDX_") {
			env = append(env, kv)
		}
	}
	return env
}

// dumpTables renders every table, every row in a fixed order. Columns
// ending in _at hold wall-clock times (interface_matches.computed_at, the
// fetch queue's retry times), which ledger replay does not reproduce and
// CLAUDE.md §4 makes informational; everything else must be equal.
func dumpTables(t *testing.T, db string) string {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, db, store.Options{Passphrase: config.Testnet.Passphrase, ReadOnly: true})
	if err != nil {
		t.Fatalf("open %s: %v", db, err)
	}
	defer func() { _ = st.Close() }() // read-only
	tables, err := st.DB.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for tables.Next() {
		var n string
		if err := tables.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if err := tables.Close(); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, tbl := range names {
		cols, err := st.DB.QueryContext(ctx, `SELECT name FROM pragma_table_info(?) ORDER BY cid`, tbl)
		if err != nil {
			t.Fatal(err)
		}
		var keep []string
		for cols.Next() {
			var c string
			if err := cols.Scan(&c); err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(c, "_at") {
				keep = append(keep, `"`+c+`"`)
			}
		}
		if err := cols.Close(); err != nil {
			t.Fatal(err)
		}
		order := make([]string, len(keep))
		for i := range keep {
			order[i] = fmt.Sprint(i + 1)
		}
		q := "SELECT " + strings.Join(keep, ", ") + ` FROM "` + tbl + `" ORDER BY ` + strings.Join(order, ", ") // #nosec G202 -- names read from sqlite_master
		rows, err := st.DB.QueryContext(ctx, q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		fmt.Fprintf(&b, "== %s (%s)\n", tbl, strings.Join(keep, ", "))
		for rows.Next() {
			vals := make([]any, len(keep))
			ptrs := make([]any, len(keep))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for i, v := range vals {
				if raw, ok := v.([]byte); ok {
					vals[i] = string(raw)
				}
			}
			fmt.Fprintf(&b, "%v\n", vals)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return b.String()
}

// checkReference guards the comparison itself: an uninterrupted run that
// wrote nothing would make every killed run trivially equal.
func checkReference(t *testing.T, dump string) {
	t.Helper()
	count := func(tbl string) int {
		_, rest, ok := strings.Cut(dump, "== "+tbl+" (")
		if !ok {
			t.Fatalf("reference dump has no %s table", tbl)
		}
		_, rest, _ = strings.Cut(rest, "\n")
		body, _, _ := strings.Cut(rest, "== ")
		return strings.Count(body, "\n")
	}
	rounds := killLatestLedger / killEvery
	for _, c := range []struct {
		tbl  string
		want int
	}{
		{"contracts", killContracts},
		{"wasm", len(killWasm)},
		{"exec_refs", 1},
	} {
		if got := count(c.tbl); got != c.want {
			t.Errorf("reference %s has %d rows, want %d", c.tbl, got, c.want)
		}
	}
	// Every generation after the first upgrades each Wasm contract and,
	// through the reference, each reference contract.
	if got := count("contract_versions"); got <= killContracts {
		t.Errorf("reference contract_versions has %d rows; with %d rounds over %d contracts there must be upgrades", got, rounds, killContracts)
	}
	for _, tbl := range []string{"wasm_claims", "interface_matches"} {
		if count(tbl) == 0 {
			t.Errorf("reference %s is empty", tbl)
		}
	}
	if !strings.Contains(dump, fmt.Sprintf("[last_ledger %d]", killLatestLedger)) {
		t.Errorf("reference last_ledger is not %d", killLatestLedger)
	}
}

// firstDifference shows the first differing line of two dumps with the
// table it belongs to.
func firstDifference(want, got string) string {
	w, g := strings.Split(want, "\n"), strings.Split(got, "\n")
	table := ""
	for i := 0; i < len(w) || i < len(g); i++ {
		var wl, gl string
		if i < len(w) {
			wl = w[i]
		}
		if i < len(g) {
			gl = g[i]
		}
		if strings.HasPrefix(wl, "== ") {
			table = wl
		}
		if wl != gl {
			return fmt.Sprintf("in %s, line %d:\n  uninterrupted: %s\n  killed:        %s", table, i+1, wl, gl)
		}
	}
	return "(dumps are equal)"
}
