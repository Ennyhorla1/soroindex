package api

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// twoNetworkServer serves testnet and mainnet from one process, as
// multi-network serve does, with metrics on.
func twoNetworkServer(t *testing.T, global int, perNetwork map[string]int) *Server {
	t.Helper()
	s, err := New(Options{
		Networks: map[string]Backend{
			"testnet": {Store: apiStore(t, nil), Network: "testnet", RPC: tip{sequence: 10}},
			"mainnet": {Store: apiStore(t, nil), Network: "mainnet", RPC: tip{sequence: 20}},
		},
		RateLimit:         global,
		NetworkRateLimits: perNetwork,
		Metrics:           true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func fromPeer(t *testing.T, s *Server, path string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.RemoteAddr = "192.0.2.7:4000"
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestPerNetworkRateLimits(t *testing.T) {
	// mainnet is the public API with a tight limit; testnet keeps the
	// global one.
	s := twoNetworkServer(t, 5, map[string]int{"mainnet": 2})

	for i := 1; i <= 2; i++ {
		w := fromPeer(t, s, "/v1/stats?network=mainnet")
		if w.Code != 200 {
			t.Fatalf("mainnet request %d: status %d", i, w.Code)
		}
		if got := w.Header().Get("RateLimit-Limit"); got != "2" {
			t.Fatalf("mainnet RateLimit-Limit = %q, want 2", got)
		}
	}
	if w := fromPeer(t, s, "/v1/stats?network=mainnet"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("third mainnet request: status %d, want 429", w.Code)
	}

	// The same peer's testnet budget is separate and uses the global limit.
	for i := 1; i <= 5; i++ {
		w := fromPeer(t, s, "/v1/stats?network=testnet")
		if w.Code != 200 {
			t.Fatalf("testnet request %d after mainnet was exhausted: status %d", i, w.Code)
		}
		if got := w.Header().Get("RateLimit-Limit"); got != "5" {
			t.Fatalf("testnet RateLimit-Limit = %q, want the global 5", got)
		}
		if want := 5 - i; w.Header().Get("RateLimit-Remaining") != strconv.Itoa(want) {
			t.Fatalf("testnet request %d: RateLimit-Remaining = %q, want %d", i, w.Header().Get("RateLimit-Remaining"), want)
		}
	}
	if w := fromPeer(t, s, "/v1/stats?network=testnet"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("sixth testnet request: status %d, want 429", w.Code)
	}
}

func TestPerNetworkLimitZeroTurnsLimitingOffForThatNetwork(t *testing.T) {
	s := twoNetworkServer(t, 1, map[string]int{"testnet": 0})
	for i := 0; i < 3; i++ {
		w := fromPeer(t, s, "/v1/stats?network=testnet")
		if w.Code != 200 || w.Header().Get("RateLimit-Limit") != "" {
			t.Fatalf("testnet request %d: status %d, RateLimit-Limit %q; want 200 and no header", i, w.Code, w.Header().Get("RateLimit-Limit"))
		}
	}
	if w := fromPeer(t, s, "/v1/stats?network=mainnet"); w.Code != 200 {
		t.Fatalf("first mainnet request: %d", w.Code)
	}
	if w := fromPeer(t, s, "/v1/stats?network=mainnet"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("second mainnet request: %d, want 429 under the global limit 1", w.Code)
	}
}

func TestNewRejectsInvalidNetworkRateLimits(t *testing.T) {
	store := apiStore(t, nil)
	for name, limits := range map[string]map[string]int{
		"network not served": {"mainnet": 10},
		"negative":           {"testnet": -1},
	} {
		if _, err := New(Options{Store: store, Network: "testnet", NetworkRateLimits: limits}); err == nil {
			t.Errorf("%s: New accepted %v", name, limits)
		}
	}
	if _, err := New(Options{Store: store, Network: "testnet", NetworkRateLimits: map[string]int{"testnet": 3}}); err != nil {
		t.Errorf("single-network override rejected: %v", err)
	}
}

func TestMetricsCarryBoundedNetworkLabel(t *testing.T) {
	s := twoNetworkServer(t, 1, map[string]int{"testnet": 10})
	fromPeer(t, s, "/v1/stats?network=testnet")
	fromPeer(t, s, "/v1/stats?network=testnet")
	fromPeer(t, s, "/v1/stats?network=mainnet")
	fromPeer(t, s, "/v1/stats?network=mainnet") // 429 under mainnet's limit of 1
	fromPeer(t, s, "/v1/stats?network=devnet")  // rejected before any network is chosen
	fromPeer(t, s, "/v1/stats?network="+strings.Repeat("x", 300))
	fromPeer(t, s, "/v1/stats") // network required with two served

	samples, _ := parseExposition(t, serve(t, s, MetricsPath).Body.String())
	counts := map[string]float64{}
	for _, sm := range samples {
		if sm.name == "soroindex_open_streams" {
			continue // a process-wide gauge: the stream caps are not per network
		}
		network, ok := sm.labels["network"]
		if !ok {
			t.Fatalf("%s has no network label: %v", sm.name, sm.labels)
		}
		if network != "testnet" && network != "mainnet" && network != noNetwork {
			t.Fatalf("network label %q is not a served network or %q", network, noNetwork)
		}
		if sm.name == "soroindex_http_requests_total" {
			counts[sm.labels["route"]+" "+network+" "+sm.labels["code"]] += sm.value
		}
	}
	want := map[string]float64{
		"GET /v1/stats testnet 200": 2,
		"GET /v1/stats mainnet 200": 1,
		"unmatched mainnet 429":     1,
		"unmatched none 400":        3,
	}
	for k, v := range want {
		if counts[k] != v {
			t.Errorf("%s = %v, want %v (all: %v)", k, counts[k], v, counts)
		}
	}
}
