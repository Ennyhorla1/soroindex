package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCacheControlPerEndpoint(t *testing.T) {
	s := catalogServer(t)
	id := catalogID(t, 1)
	hash := strings.Repeat("0", 63) + "1"
	cases := []struct {
		path, want string
	}{
		{"/v1/contracts", "public, max-age=10"},
		{"/contracts", "public, max-age=10"},
		{"/v1/contracts/" + id, "public, max-age=10"},
		{"/v1/contracts/" + id + "/history", "public, max-age=10"},
		{"/v1/wasm/" + hash, "public, max-age=10"},
		{"/v1/seps", "public, max-age=10"},
		{"/v1/stats", "public, max-age=10"},
		{"/v1/stats/toolchains", "public, max-age=10"},
		{"/v1/health", "no-store"},
		{"/nope", "no-store"},
		{"/v1/contracts?limit=bogus", "no-store"},
	}
	for _, tc := range cases {
		t.Run(tc.path+" sends "+tc.want, func(t *testing.T) {
			w := getWith(t, s, tc.path, "")
			if got := w.Header().Get("Cache-Control"); got != tc.want {
				t.Fatalf("status %d Cache-Control = %q, want %q", w.Code, got, tc.want)
			}
		})
	}
}

func TestCacheControlOn304(t *testing.T) {
	s := catalogServer(t)
	etag := getWith(t, s, "/v1/seps", "").Header().Get("ETag")
	w := getWith(t, s, "/v1/seps", etag)
	if w.Code != http.StatusNotModified || w.Header().Get("Cache-Control") != "public, max-age=10" {
		t.Fatalf("%d Cache-Control = %q", w.Code, w.Header().Get("Cache-Control"))
	}
}

func TestCacheControlUpgradeStreamIsNoStore(t *testing.T) {
	s := catalogServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest(http.MethodGet, "/v1/events/upgrades", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
}

func TestCacheControlConfigurable(t *testing.T) {
	for _, tc := range []struct {
		name string
		age  time.Duration
		want string
	}{
		{"zero uses the default", 0, "public, max-age=10"},
		{"a configured age", 90 * time.Second, "public, max-age=90"},
		{"a sub-second age rounds down to zero", 500 * time.Millisecond, "public, max-age=0"},
		{"negative forces revalidation", -1, "no-cache"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := catalogServer(t)
			s.options.CacheMaxAge = tc.age
			if got := getWith(t, s, "/v1/seps", "").Header().Get("Cache-Control"); got != tc.want {
				t.Fatalf("Cache-Control = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestResponsesNameTheirNetwork(t *testing.T) {
	s := catalogServer(t)
	if got := getWith(t, s, "/v1/seps", "").Header().Get("X-Index-Network"); got != "testnet" {
		t.Fatalf("X-Index-Network = %q, want testnet", got)
	}
	if got := getWith(t, s, "/v1/health", "").Header().Get("X-Index-Network"); got != "" {
		t.Fatalf("uncached health response names network %q", got)
	}
}

func TestCacheControlMetricsIsNoStore(t *testing.T) {
	s := catalogServer(t)
	s.options.Metrics = true
	if got := getWith(t, s, MetricsPath, "").Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
}
