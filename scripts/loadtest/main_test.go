package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeIndex answers like the API enough for the load generator: a catalog
// page with contracts and hashes, and 200 for everything else. Paths are
// counted so a test can see what was asked.
func fakeIndex(t *testing.T, failPath string) (*httptest.Server, *[3]atomic.Int64) {
	t.Helper()
	var hits [3]atomic.Int64 // contracts list, single contract, wasm
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case failPath != "" && strings.HasPrefix(r.URL.Path, failPath):
			http.Error(w, "boom", http.StatusInternalServerError)
		case r.URL.Path == "/v1/contracts":
			hits[0].Add(1)
			_, _ = fmt.Fprint(w, `{"contracts":[{"contract_id":"CA","wasm_hash":"aa"},{"contract_id":"CB","wasm_hash":"bb"}],"next_cursor":null}`)
		case strings.HasPrefix(r.URL.Path, "/v1/contracts/"):
			hits[1].Add(1)
			_, _ = fmt.Fprint(w, `{}`)
		case strings.HasPrefix(r.URL.Path, "/v1/wasm/"):
			hits[2].Add(1)
			_, _ = fmt.Fprint(w, `{}`)
		default:
			_, _ = fmt.Fprint(w, `{}`)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestParseMix(t *testing.T) {
	m, err := parseMix("contract=3,wasm=1")
	if err != nil || m["contract"] != 3 || m["wasm"] != 1 || m["stats"] != 0 {
		t.Fatalf("mix = %v, %v", m, err)
	}
	for _, bad := range []string{"nope=1", "contract", "contract=-1", "contract=x", "contract=0"} {
		if _, err := parseMix(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	def, err := parseMix("")
	if err != nil || def["implements"] == 0 {
		t.Fatalf("default mix %v %v", def, err)
	}
}

func TestPercentile(t *testing.T) {
	var ds []time.Duration
	for i := 1; i <= 100; i++ {
		ds = append(ds, time.Duration(i)*time.Millisecond)
	}
	s := stats("x", 1, ds, 0, time.Second)
	if s.P50 != 50 || s.P95 != 95 || s.P99 != 99 || s.Max != 100 {
		t.Errorf("percentiles %v %v %v %v", s.P50, s.P95, s.P99, s.Max)
	}
	if e := stats("none", 1, nil, 0, time.Second); e.P95 != 0 || e.Requests != 0 {
		t.Errorf("empty = %+v", e)
	}
}

func TestRunReportsPerRouteAndIsSeeded(t *testing.T) {
	srv, hits := fakeIndex(t, "")
	args := []string{"-url", srv.URL, "-duration", "300ms", "-warmup", "0", "-concurrency", "2", "-mix", "contract=1,wasm=1", "-json", "-commit", "test"}
	var out, errb bytes.Buffer
	if code := run(args, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	var rep report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Routes) != 2 || rep.Total.Requests == 0 || rep.Total.Errors != 0 || rep.Commit != "test" || rep.Sampled.Contracts != 2 {
		t.Fatalf("report %+v", rep)
	}
	for _, r := range rep.Routes {
		if r.Requests == 0 || r.P50 > r.P95 || r.P95 > r.P99 || r.P99 > r.Max {
			t.Errorf("route %+v is empty or not ordered", r)
		}
	}
	if hits[1].Load() == 0 || hits[2].Load() == 0 {
		t.Errorf("requests per route: contract %d wasm %d", hits[1].Load(), hits[2].Load())
	}
}

func TestRunFailsOnErrorsAndMissedTargets(t *testing.T) {
	srv, _ := fakeIndex(t, "/v1/wasm/")
	var out, errb bytes.Buffer
	args := []string{"-url", srv.URL, "-duration", "200ms", "-warmup", "0", "-concurrency", "1", "-mix", "wasm=1"}
	if code := run(args, &out, &errb); code != 1 || !strings.Contains(out.String(), "wasm") {
		t.Fatalf("server errors: exit %d\n%s", code, out.String())
	}
	good, _ := fakeIndex(t, "")
	targets := filepath.Join(t.TempDir(), "t.json")
	if err := os.WriteFile(targets, []byte(`{"contract": 0.000001, "stats": 5}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	args = []string{"-url", good.URL, "-duration", "200ms", "-warmup", "0", "-concurrency", "1", "-mix", "contract=1", "-targets", targets}
	if code := run(args, &out, &errb); code != 1 || !strings.Contains(out.String(), "TARGET MISSED contract") || !strings.Contains(out.String(), "stats: has a target but was not in the mix") {
		t.Fatalf("targets: exit %d\n%s", code, out.String())
	}
}

func TestRunRefusesBadInput(t *testing.T) {
	var out, errb bytes.Buffer
	for _, args := range [][]string{{"-url", "ftp://x"}, {"-concurrency", "0"}, {"-mix", "bogus=1"}, {"-duration", "0s"}} {
		if code := run(args, &out, &errb); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, `{"contracts":[]}`) }))
	defer empty.Close()
	if code := run([]string{"-url", empty.URL, "-duration", "100ms"}, &out, &errb); code != 2 {
		t.Errorf("empty index: exit %d, want 2", code)
	}
}
