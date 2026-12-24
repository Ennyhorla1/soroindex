package api

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func streamServer(t *testing.T, o Options) (*Server, *httptest.Server) {
	t.Helper()
	o.Store = apiStore(t, nil)
	o.Network = "testnet"
	o.RPC = tip{sequence: 1}
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return s, ts
}

// openStream opens GET /v1/events/upgrades and returns once the server has
// sent its first bytes, so the stream counts as open.
func openStream(t *testing.T, base string) (*http.Response, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/events/upgrades", nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		cancel()
		t.Fatalf("stream status = %d, want 200", resp.StatusCode)
	}
	return resp, cancel
}

func waitOpen(t *testing.T, s *Server, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for s.streams.open() != want {
		if time.Now().After(deadline) {
			t.Fatalf("open streams = %d, want %d", s.streams.open(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestStreamCapAnswers429AtTheLimit(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts Options
	}{
		{"global", Options{MaxStreams: 1}},
		{"per ip", Options{MaxStreamsPerIP: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, ts := streamServer(t, tc.opts)
			first, cancel := openStream(t, ts.URL)
			defer cancel()
			defer func() { _ = first.Body.Close() }()
			waitOpen(t, s, 1)

			resp, err := http.Get(ts.URL + "/v1/events/upgrades")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			if resp.StatusCode != http.StatusTooManyRequests {
				t.Fatalf("status = %d at the cap, want 429", resp.StatusCode)
			}
			var body struct {
				Error struct{ Code, Message string } `json:"error"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.Error.Code != "rate_limited" {
				t.Fatalf("body = %+v, %v; want the standard rate_limited error", body, err)
			}

			// Closing the first stream frees its slot.
			cancel()
			waitOpen(t, s, 0)
			again, cancel2 := openStream(t, ts.URL)
			defer cancel2()
			_ = again.Body.Close()
		})
	}
}

func TestStreamCapZeroIsOff(t *testing.T) {
	s, ts := streamServer(t, Options{})
	var cancels []context.CancelFunc
	for i := 0; i < 5; i++ {
		resp, cancel := openStream(t, ts.URL)
		defer func() { _ = resp.Body.Close() }()
		cancels = append(cancels, cancel)
	}
	waitOpen(t, s, 5)
	for _, c := range cancels {
		c()
	}
}

func TestNegativeStreamCapIsRejected(t *testing.T) {
	if _, err := New(Options{Store: apiStore(t, nil), Network: "testnet", RPC: tip{sequence: 1}, MaxStreams: -1}); err == nil {
		t.Fatal("negative MaxStreams accepted")
	}
}

// TestCloseStreamsEndsOpenStreamsPromptly is the shutdown case: with the
// streams ticking every five seconds, only the shutdown signal can end them.
func TestCloseStreamsEndsOpenStreamsPromptly(t *testing.T) {
	s, ts := streamServer(t, Options{})
	resp, cancel := openStream(t, ts.URL)
	defer cancel()
	defer func() { _ = resp.Body.Close() }()
	waitOpen(t, s, 1)

	start := time.Now()
	s.CloseStreams()
	s.CloseStreams() // idempotent
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the stream did not end after CloseStreams")
	}
	waitOpen(t, s, 0)
	if time.Since(start) > 2*time.Second {
		t.Fatalf("stream took %v to end", time.Since(start))
	}

	// A stream opened after the signal ends at once as well.
	late, cancelLate := openStream(t, ts.URL)
	defer cancelLate()
	defer func() { _ = late.Body.Close() }()
	lateDone := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, late.Body)
		close(lateDone)
	}()
	select {
	case <-lateDone:
	case <-time.After(2 * time.Second):
		t.Fatal("a stream opened after CloseStreams did not end")
	}
}

func TestOpenStreamsAppearInMetrics(t *testing.T) {
	s, ts := streamServer(t, Options{Metrics: true})
	metric := func() string {
		resp, err := http.Get(ts.URL + MetricsPath)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "soroindex_open_streams ") {
				return sc.Text()
			}
		}
		return ""
	}
	if got := metric(); got != "soroindex_open_streams 0" {
		t.Fatalf("metric = %q, want soroindex_open_streams 0", got)
	}
	resp, cancel := openStream(t, ts.URL)
	defer cancel()
	defer func() { _ = resp.Body.Close() }()
	waitOpen(t, s, 1)
	if got := metric(); got != "soroindex_open_streams 1" {
		t.Fatalf("metric = %q, want soroindex_open_streams 1", got)
	}
}
