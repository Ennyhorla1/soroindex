package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Soroban-CII/soroindex/internal/api"
	"github.com/Soroban-CII/soroindex/internal/rpc"
	"github.com/Soroban-CII/soroindex/internal/store"
	"github.com/Soroban-CII/soroindex/pkg/client"
	"github.com/stellar/go-stellar-sdk/strkey"
)

const (
	watchHashA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	watchHashB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func watchContractID(t *testing.T, n byte) string {
	t.Helper()
	var b [32]byte
	b[0] = n
	id, err := strkey.Encode(strkey.VersionByteContract, b[:])
	if err != nil {
		t.Fatal(err)
	}
	return id
}

type watchTip struct{}

func (watchTip) GetLatestLedger(context.Context) (rpc.LatestLedger, error) {
	return rpc.LatestLedger{Sequence: 100}, nil
}

// watchAPIServer serves the real API over a store where contract 1 is
// deployed at ledger 10 with Wasm A (declares SEP-41, SEP-41 matches) and
// upgraded at ledger 20 to Wasm B (declares SEP-41 and SEP-44, SEP-41 is only
// partial). The stream ticks every 10 ms.
func watchAPIServer(t *testing.T) *httptest.Server {
	t.Helper()
	ctx := context.Background()
	path := t.TempDir() + "/watch.db"
	w, err := store.Open(ctx, path, store.Options{Passphrase: "test"})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := w.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for n := byte(1); n <= 2; n++ {
		id := watchContractID(t, n)
		must(tx.UpsertContract(ctx, store.ContractRow{ID: id, Kind: "wasm", CurrentWasmHash: watchHashB, UpdatedLedger: 20}))
		_, err = tx.SetVersion(ctx, store.Version{ContractID: id, WasmHash: watchHashA, FromLedger: 10 * uint32(n)})
		must(err)
		_, err = tx.SetVersion(ctx, store.Version{ContractID: id, WasmHash: watchHashB, FromLedger: 10*uint32(n) + 10})
		must(err)
	}
	for hash, claims := range map[string][]int{watchHashA: {41}, watchHashB: {41, 44}} {
		must(tx.UpsertWasm(ctx, store.WasmRow{Hash: hash, HasMeta: true, HasSpec: true, MetaJSON: "[]", ParseStatus: "ok", ParserVersion: "1"}))
		var rows []store.ClaimRow
		for _, sep := range claims {
			rows = append(rows, store.ClaimRow{SEP: sep, RawToken: fmt.Sprint(sep)})
		}
		must(tx.ReplaceClaims(ctx, hash, "sep47-meta", rows))
	}
	for hash, status := range map[string]string{watchHashA: "match", watchHashB: "partial"} {
		must(tx.UpsertMatch(ctx, store.MatchRow{Hash: hash, SEP: 41, RulesetVersion: "current", Status: status, OKCount: 10,
			MissingJSON: "[]", MismatchedJSON: "[]", MatchedVariantsJSON: "{}", ComputedAt: "2026-12-23T00:00:00Z"}))
	}
	must(tx.SetLastLedger(ctx, 30))
	must(tx.Commit())
	must(w.Close())
	ro, err := store.Open(ctx, path, store.Options{Passphrase: "test", ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ro.Close() })
	s, err := api.New(api.Options{Store: ro, Network: "testnet", RPC: watchTip{}, Rulesets: map[int]string{41: "current"}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), api.TestTickerIntervalKey, 10*time.Millisecond)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestWatchAgainstAPIServer(t *testing.T) {
	srv := watchAPIServer(t)
	id1 := watchContractID(t, 1)

	t.Run("json prints each upgrade with the change in claims", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run([]string{"watch", "--server", srv.URL, "--json", "--max-events", "2", "--contract", id1}, &stdout, &stderr)
		if code != exitOK {
			t.Fatalf("exit %d, stderr: %s", code, stderr.String())
		}
		lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
		if len(lines) != 2 {
			t.Fatalf("got %d lines, want 2: %s", len(lines), stdout.String())
		}
		var first, second watchedChange
		if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
			t.Fatal(err)
		}
		if first.ContractID != id1 || first.Ledger != 10 || first.PreviousHash != nil || first.NewHash == nil || *first.NewHash != watchHashA {
			t.Errorf("first event = %+v", first.VersionChange)
		}
		if got := first.Claims.DeclaredAdded; len(got) != 1 || got[0] != 41 {
			t.Errorf("first declared_added = %v, want [41]", got)
		}
		if second.Ledger != 20 || second.PreviousHash == nil || *second.PreviousHash != watchHashA {
			t.Errorf("second event = %+v", second.VersionChange)
		}
		if got := second.Claims.DeclaredAdded; len(got) != 1 || got[0] != 44 {
			t.Errorf("second declared_added = %v, want [44]", got)
		}
		if got := second.Claims.Inferred; len(got) != 1 || got[0] != (inferredChange{SEP: 41, From: "match", To: "partial"}) {
			t.Errorf("second inferred = %v, want SEP-41 match -> partial", got)
		}
	})

	t.Run("human output says what changed", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := run([]string{"watch", "--server", srv.URL, "--max-events", "2", "--contract", id1}, &stdout, &stderr)
		if code != exitOK {
			t.Fatalf("exit %d, stderr: %s", code, stderr.String())
		}
		for _, want := range []string{
			"ledger 20  " + id1 + "  wasm  aaaaaaaa -> bbbbbbbb",
			"  declared: +44",
			"  inferred SEP-41: match -> partial",
			"ledger 10  " + id1 + "  wasm  none -> aaaaaaaa",
			"  inferred SEP-41: none -> match",
		} {
			if !strings.Contains(stdout.String(), want) {
				t.Errorf("output missing %q:\n%s", want, stdout.String())
			}
		}
	})

	t.Run("the contract filter and since are sent to the server", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		id2 := watchContractID(t, 2)
		code := run([]string{"watch", "--server", srv.URL, "--json", "--max-events", "1", "--contract", id2, "--since", "25"}, &stdout, &stderr)
		if code != exitOK {
			t.Fatalf("exit %d, stderr: %s", code, stderr.String())
		}
		var got watchedChange
		if err := json.Unmarshal([]byte(strings.TrimSpace(stdout.String())), &got); err != nil {
			t.Fatal(err)
		}
		if got.ContractID != id2 || got.Ledger != 30 {
			t.Errorf("event = %+v, want contract 2 at ledger 30 (the only change after 25)", got.VersionChange)
		}
	})
}

// Ctrl-C and SIGTERM cancel the context; the watch then returns without an
// error, so the exit status is 0.
func TestWatchStopsCleanlyOnInterrupt(t *testing.T) {
	srv := watchAPIServer(t)
	// A ledger after every change: the stream stays open and silent.
	cfg, err := newWatchConfig(srv.URL, "", "", "", 1000, time.Second, 0, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	var stdout, stderr bytes.Buffer
	go func() { done <- watch(ctx, cfg, &stdout, &stderr) }()
	time.Sleep(150 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("watch returned %v after the interrupt, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not stop after the context ended")
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), "stopped") {
		t.Errorf("stdout %q, stderr %q: want nothing on stdout and a stop note on stderr", stdout.String(), stderr.String())
	}
}

// fakeUpgradeServer plays a server that drops the connection after its first
// event, to see what the watch sends when it reconnects.
type fakeUpgradeServer struct {
	mu       sync.Mutex
	requests []fakeRequest
}

type fakeRequest struct{ LastEventID, Since, Contract string }

func (f *fakeUpgradeServer) handler(t *testing.T) http.Handler {
	hash := func(c byte) string { return strings.Repeat(string(c), 64) }
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/wasm/{hash}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, `{"wasm_hash":%q,"claims":[],"interface_matches":[],"anomalies":[],"contracts":[]}`, r.PathValue("hash")) // #nosec G705 -- a test server echoing a JSON-quoted path value
	})
	mux.HandleFunc("GET /v1/events/upgrades", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		n := len(f.requests)
		f.requests = append(f.requests, fakeRequest{r.Header.Get("Last-Event-ID"), r.URL.Query().Get("since"), r.URL.Query().Get("contract")})
		f.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		event := func(ledger int, from, to byte) {
			_, _ = fmt.Fprintf(w, "id: %d\ndata: {\"contract_id\":%q,\"previous_wasm_hash\":%q,\"new_wasm_hash\":%q,\"ledger\":%d,\"kind\":\"wasm\"}\n\n",
				ledger, "CA", hash(from), hash(to), ledger)
			w.(http.Flusher).Flush()
		}
		switch n {
		case 0:
			event(10, 'a', 'b') // then the handler returns: the connection ends
		case 1:
			event(20, 'b', 'c')
			<-r.Context().Done()
		default:
			t.Errorf("unexpected request %d", n)
		}
	})
	return mux
}

func TestWatchResumesWithLastEventID(t *testing.T) {
	fake := &fakeUpgradeServer{}
	srv := httptest.NewServer(fake.handler(t))
	defer srv.Close()

	id1 := watchContractID(t, 1)
	cfg, err := newWatchConfig(srv.URL, "", id1, "41", 5, 10*time.Millisecond, 0, 2, true)
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := watch(ctx, cfg, &stdout, &stderr); err != nil {
		t.Fatalf("watch: %v\nstderr: %s", err, stderr.String())
	}

	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.requests) != 2 {
		t.Fatalf("server saw %d requests, want 2: %+v", len(fake.requests), fake.requests)
	}
	if first := fake.requests[0]; first.LastEventID != "" || first.Since != "5" || first.Contract != id1 {
		t.Errorf("first request = %+v, want since=5, the contract filter and no Last-Event-ID", first)
	}
	if second := fake.requests[1]; second.LastEventID != "10" || second.Since != "" || second.Contract != id1 {
		t.Errorf("second request = %+v, want Last-Event-ID 10, no since and the same contract filter", second)
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"ledger":10`) || !strings.Contains(lines[1], `"ledger":20`) {
		t.Errorf("stdout = %q, want events for ledgers 10 and 20, each once", stdout.String())
	}
	if !strings.Contains(stderr.String(), "reconnecting after ledger 10") {
		t.Errorf("stderr = %q, want a reconnect note", stderr.String())
	}
}

func TestWatchGivesUpAndRefusals(t *testing.T) {
	t.Run("a server error answer is not retried", func(t *testing.T) {
		requests := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests++
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"error":{"code":"bad_request","message":"invalid sep list"}}`)
		}))
		defer srv.Close()
		var stdout, stderr bytes.Buffer
		code := run([]string{"watch", "--server", srv.URL, "--reconnect-delay", "1ms"}, &stdout, &stderr)
		if code != exitError || requests != 1 || !strings.Contains(stderr.String(), "invalid sep list") {
			t.Errorf("exit %d after %d requests, stderr %q: want exit 1 after one request naming the server's message", code, requests, stderr.String())
		}
	})
	t.Run("a dead server ends after max-retries reconnects", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		url := srv.URL
		srv.Close()
		var stdout, stderr bytes.Buffer
		code := run([]string{"watch", "--server", url, "--reconnect-delay", "1ms", "--max-retries", "2"}, &stdout, &stderr)
		if code != exitError || strings.Count(stderr.String(), "reconnecting") != 2 || !strings.Contains(stderr.String(), "no upgrade after 2 reconnects") {
			t.Errorf("exit %d, stderr %q: want 2 reconnect notes, then the give-up error", code, stderr.String())
		}
	})
	t.Run("bad flags", func(t *testing.T) {
		for _, args := range [][]string{
			{"watch", "--server", "ftp://x"},
			{"watch", "--server", "not a url"},
			{"watch", "--contract", "nope"},
			{"watch", "--sep", "abc"},
			{"watch", "--max-retries", "-1"},
			{"watch", "stray"},
		} {
			var stdout, stderr bytes.Buffer
			if code := run(args, &stdout, &stderr); code != exitError || stdout.Len() != 0 {
				t.Errorf("%v: exit %d, stdout %q, want exit 1 and nothing on stdout (stderr %q)", args, code, stdout.String(), stderr.String())
			}
		}
	})
}

func TestDiffClaims(t *testing.T) {
	// The common case is covered through the API in TestWatchAgainstAPIServer;
	// this pins a Wasm that drops a claim, and "nothing changed".
	detail := func(claims []int, matches map[int]string) *client.WasmDetail {
		d := &client.WasmDetail{}
		for _, sep := range claims {
			d.Claims = append(d.Claims, client.WasmClaim{SEP: sep})
		}
		for sep, status := range matches {
			d.Matches = append(d.Matches, client.WasmMatch{SEP: sep, Status: status})
		}
		return d
	}
	prev := detail([]int{41, 44}, map[int]string{41: "match", 44: "match"})
	next := detail([]int{41}, map[int]string{41: "match"})
	got := diffClaims(prev, next)
	if len(got.DeclaredRemoved) != 1 || got.DeclaredRemoved[0] != 44 || len(got.DeclaredAdded) != 0 {
		t.Errorf("declared = +%v -%v, want -[44]", got.DeclaredAdded, got.DeclaredRemoved)
	}
	if len(got.Inferred) != 1 || got.Inferred[0] != (inferredChange{SEP: 44, From: "match"}) {
		t.Errorf("inferred = %v, want SEP-44 match -> none", got.Inferred)
	}
	if !diffClaims(nil, nil).empty() || !diffClaims(next, next).empty() {
		t.Error("no change must be empty")
	}
}
