package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// stubServer answers every /v1 path with one fixed status and body and records
// the last request, so each client method can be tested for success, API
// errors and undecodable bodies without a store behind it.
func stubServer(t *testing.T, status int, body string) (*httptest.Server, *atomic.Pointer[http.Request]) {
	t.Helper()
	var last atomic.Pointer[http.Request]
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		last.Store(r.Clone(context.Background()))
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, &last
}

// methodCalls lists every exported request method of Client with arguments
// that reach the network.
func methodCalls() map[string]func(context.Context, *Client) error {
	return map[string]func(context.Context, *Client) error{
		"Contracts": func(ctx context.Context, c *Client) error { _, err := c.Contracts(ctx, ContractsFilter{}); return err },
		"LookupContracts": func(ctx context.Context, c *Client) error {
			_, err := c.LookupContracts(ctx, []string{"C1"})
			return err
		},
		"GetContract":   func(ctx context.Context, c *Client) error { _, err := c.GetContract(ctx, "C1"); return err },
		"GetHistory":    func(ctx context.Context, c *Client) error { _, err := c.GetHistory(ctx, "C1", 0, ""); return err },
		"GetWasm":       func(ctx context.Context, c *Client) error { _, err := c.GetWasm(ctx, "ab", WasmFilter{}); return err },
		"GetSEPs":       func(ctx context.Context, c *Client) error { _, err := c.GetSEPs(ctx, SEPsFilter{}); return err },
		"GetStats":      func(ctx context.Context, c *Client) error { _, err := c.GetStats(ctx); return err },
		"GetToolchains": func(ctx context.Context, c *Client) error { _, err := c.GetToolchains(ctx); return err },
		"GetHealth":     func(ctx context.Context, c *Client) error { _, err := c.GetHealth(ctx); return err },
		"UpgradesStream": func(ctx context.Context, c *Client) error {
			return c.UpgradesStream(ctx, 0, func(VersionChange) error { return nil })
		},
	}
}

func TestEveryMethodSuccessAndErrorPaths(t *testing.T) {
	okBody := `{"status":"ok","contracts":[],"history":[],"seps":[]}`
	for name, call := range methodCalls() {
		t.Run(name+" succeeds on 200", func(t *testing.T) {
			srv, _ := stubServer(t, 200, okBody)
			if err := call(context.Background(), NewClient(srv.URL)); err != nil {
				t.Fatal(err)
			}
		})
		t.Run(name+" returns a typed APIError for a structured error body", func(t *testing.T) {
			srv, _ := stubServer(t, 404, `{"error":{"code":"not_found","message":"no such thing"}}`)
			err := call(context.Background(), NewClient(srv.URL))
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Code != "not_found" || apiErr.Message != "no such thing" {
				t.Fatalf("got %v, want APIError not_found", err)
			}
			if got := apiErr.Error(); got != "not_found: no such thing" {
				t.Fatalf("Error() = %q", got)
			}
		})
		t.Run(name+" reports status and body when the error is not JSON", func(t *testing.T) {
			srv, _ := stubServer(t, 502, "bad gateway")
			// One attempt: this checks how a 5xx is reported, not the
			// retries (#366), which client_test.go covers.
			err := call(context.Background(), NewClient(srv.URL, WithRetry(RetryConfig{MaxAttempts: 1})))
			if err == nil || !strings.Contains(err.Error(), "HTTP 502") || !strings.Contains(err.Error(), "bad gateway") {
				t.Fatalf("got %v", err)
			}
		})
		t.Run(name+" stops on a cancelled context", func(t *testing.T) {
			srv, _ := stubServer(t, 200, okBody)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if err := call(ctx, NewClient(srv.URL)); !errors.Is(err, context.Canceled) {
				t.Fatalf("got %v, want context.Canceled", err)
			}
		})
		t.Run(name+" fails when the server is unreachable", func(t *testing.T) {
			srv, _ := stubServer(t, 200, okBody)
			url := srv.URL
			srv.Close()
			if err := call(context.Background(), NewClient(url)); err == nil {
				t.Fatal("expected a connection error")
			}
		})
	}
}

func TestJSONMethodsRejectUndecodableSuccessBody(t *testing.T) {
	for name, call := range methodCalls() {
		if name == "UpgradesStream" {
			continue // an SSE body is not JSON; malformed events are skipped
		}
		t.Run(name, func(t *testing.T) {
			srv, _ := stubServer(t, 200, "<html>not json</html>")
			err := call(context.Background(), NewClient(srv.URL))
			if err == nil || !strings.Contains(err.Error(), "decode response") {
				t.Fatalf("got %v, want a decode error", err)
			}
		})
	}
}

func TestRequestsRespectContextDeadline(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(func() { close(release); srv.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := NewClient(srv.URL).GetHealth(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want context.DeadlineExceeded", err)
	}
}

func TestOptionsAndRequestShape(t *testing.T) {
	t.Run("NewClient trims the trailing slash and sends the network", func(t *testing.T) {
		srv, last := stubServer(t, 200, `{}`)
		c := NewClient(srv.URL+"/", WithNetwork("testnet"))
		if _, err := c.GetStats(context.Background()); err != nil {
			t.Fatal(err)
		}
		r := last.Load()
		if r.URL.Path != "/v1/stats" || r.URL.Query().Get("network") != "testnet" || r.Header.Get("Accept") != "application/json" {
			t.Fatalf("request %s accept=%q", r.URL, r.Header.Get("Accept"))
		}
	})
	t.Run("WithHTTPClient replaces the transport client", func(t *testing.T) {
		srv, _ := stubServer(t, 200, `{}`)
		hc := &http.Client{Timeout: time.Second}
		c := NewClient(srv.URL, WithHTTPClient(hc))
		if c.httpClient != hc {
			t.Fatal("custom client not used")
		}
	})
	t.Run("WithTimeout sets the default client timeout", func(t *testing.T) {
		c := NewClient("http://x", WithTimeout(3*time.Second))
		if c.httpClient.Timeout != 3*time.Second {
			t.Fatalf("timeout %v", c.httpClient.Timeout)
		}
	})
	t.Run("WithTimeout after WithHTTPClient edits that client", func(t *testing.T) {
		hc := &http.Client{}
		c := NewClient("http://x", WithHTTPClient(hc), WithTimeout(4*time.Second))
		if hc.Timeout != 4*time.Second || c.httpClient != hc {
			t.Fatalf("timeout %v", hc.Timeout)
		}
	})
	t.Run("WithTimeout on a nil client creates one", func(t *testing.T) {
		c := &Client{}
		WithTimeout(time.Second)(c)
		if c.httpClient == nil || c.httpClient.Timeout != time.Second {
			t.Fatal("no client created")
		}
	})
	t.Run("an invalid base URL fails before sending", func(t *testing.T) {
		c := NewClient("http://bad host")
		if _, err := c.GetHealth(context.Background()); err == nil {
			t.Fatal("expected a URL error")
		}
		if err := c.UpgradesStream(context.Background(), 0, func(VersionChange) error { return nil }); err == nil {
			t.Fatal("expected a URL error from the stream")
		}
	})
}

func TestQueryParameters(t *testing.T) {
	yes, no := true, false
	tests := []struct {
		name string
		call func(*Client) error
		path string
		want map[string]string
	}{
		{"Contracts with every filter", func(c *Client) error {
			_, err := c.Contracts(context.Background(), ContractsFilter{Implements: []int{41, 47}, ImplementsAny: []int{1, 2}, Tier: "declared", Kind: "wasm", Archived: &yes, ExecRefOwner: "COWNER", Limit: 7, Cursor: "cur"})
			return err
		}, "/v1/contracts", map[string]string{"implements": "41,47", "implements_any": "1,2", "tier": "declared", "kind": "wasm", "archived": "true", "exec_ref_owner": "COWNER", "limit": "7", "cursor": "cur"}},
		{"Contracts archived=false", func(c *Client) error {
			_, err := c.Contracts(context.Background(), ContractsFilter{Archived: &no})
			return err
		}, "/v1/contracts", map[string]string{"archived": "false"}},
		{"LookupContracts joins ids", func(c *Client) error {
			_, err := c.LookupContracts(context.Background(), []string{"A", "B"})
			return err
		}, "/v1/contracts", map[string]string{"ids": "A,B"}},
		{"GetHistory with paging", func(c *Client) error {
			_, err := c.GetHistory(context.Background(), "C9", 5, "next")
			return err
		}, "/v1/contracts/C9/history", map[string]string{"limit": "5", "cursor": "next"}},
		{"GetWasm with paging", func(c *Client) error {
			_, err := c.GetWasm(context.Background(), "beef", WasmFilter{Limit: 3, Cursor: "c"})
			return err
		}, "/v1/wasm/beef", map[string]string{"limit": "3", "cursor": "c"}},
		{"GetSEPs with paging", func(c *Client) error {
			_, err := c.GetSEPs(context.Background(), SEPsFilter{Limit: 2, Cursor: "c"})
			return err
		}, "/v1/seps", map[string]string{"limit": "2", "cursor": "c"}},
		{"GetContract path", func(c *Client) error {
			_, err := c.GetContract(context.Background(), "C7")
			return err
		}, "/v1/contracts/C7", nil},
		{"GetToolchains path", func(c *Client) error {
			_, err := c.GetToolchains(context.Background())
			return err
		}, "/v1/stats/toolchains", nil},
		{"UpgradesStream since", func(c *Client) error {
			return c.UpgradesStream(context.Background(), 99, func(VersionChange) error { return nil })
		}, "/v1/events/upgrades", map[string]string{"since": "99"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, last := stubServer(t, 200, `{}`)
			if err := tt.call(NewClient(srv.URL)); err != nil {
				t.Fatal(err)
			}
			r := last.Load()
			if r.URL.Path != tt.path {
				t.Fatalf("path %q, want %q", r.URL.Path, tt.path)
			}
			for k, v := range tt.want {
				if got := r.URL.Query().Get(k); got != v {
					t.Errorf("query %s = %q, want %q", k, got, v)
				}
			}
		})
	}
}

func TestLookupContractsRejectsEmptyList(t *testing.T) {
	if _, err := NewClient("http://127.0.0.1:1").LookupContracts(context.Background(), nil); err == nil {
		t.Fatal("expected an error for an empty id list")
	}
}

// pagedServer serves three pages of every paged endpoint, keyed by cursor,
// and counts requests so tests can see that an iterator stops when it should.
func pagedServer(t *testing.T, failOnCursor string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		cur := r.URL.Query().Get("cursor")
		if failOnCursor != "" && cur == failOnCursor {
			w.WriteHeader(500)
			_, _ = io.WriteString(w, `{"error":{"code":"internal","message":"boom"}}`)
			return
		}
		next := map[string]string{"": "p2", "p2": "p3"}[cur]
		nextJSON := "null"
		if next != "" {
			nextJSON = `"` + next + `"`
		}
		item := cur
		if item == "" {
			item = "p1"
		}
		switch r.URL.Path {
		case "/v1/contracts":
			_, _ = fmt.Fprintf(w, `{"contracts":[{"contract_id":%q}],"next_cursor":%s}`, item, nextJSON) // #nosec G705 -- test stub output
		case "/v1/seps":
			_, _ = fmt.Fprintf(w, `{"seps":[{"sep":%d}],"next_cursor":%s}`, len(item), nextJSON) // #nosec G705 -- test stub output
		default:
			_, _ = fmt.Fprintf(w, `{"contract_id":"C","history":[{"from_ledger":%d}],"next_cursor":%s}`, len(item), nextJSON) // #nosec G705 -- test stub output
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestIteratorsFollowCursorsToTheEnd(t *testing.T) {
	ctx := context.Background()
	t.Run("ContractsIterator", func(t *testing.T) {
		srv, hits := pagedServer(t, "")
		it := NewClient(srv.URL).ContractsIterator(ctx, ContractsFilter{})
		if it.Page() != nil || it.Contracts() != nil {
			t.Fatal("iterator must be empty before Next")
		}
		var ids []string
		for it.Next() {
			for _, c := range it.Contracts() {
				ids = append(ids, c.ID)
			}
			if it.Page() == nil {
				t.Fatal("no page")
			}
		}
		if it.Err() != nil || strings.Join(ids, ",") != "p1,p2,p3" || hits.Load() != 3 {
			t.Fatalf("ids %v hits %d err %v", ids, hits.Load(), it.Err())
		}
		if it.Next() || hits.Load() != 3 {
			t.Fatal("exhausted iterator must not fetch again")
		}
	})
	t.Run("HistoryIterator", func(t *testing.T) {
		srv, hits := pagedServer(t, "")
		it := NewClient(srv.URL).HistoryIterator(ctx, "C", 0)
		if it.Page() != nil || it.History() != nil {
			t.Fatal("iterator must be empty before Next")
		}
		n := 0
		for it.Next() {
			n += len(it.History())
			if it.Page() == nil {
				t.Fatal("no page")
			}
		}
		if it.Err() != nil || n != 3 || hits.Load() != 3 {
			t.Fatalf("n %d hits %d err %v", n, hits.Load(), it.Err())
		}
		if it.Next() {
			t.Fatal("exhausted iterator advanced")
		}
	})
	t.Run("SEPsIterator", func(t *testing.T) {
		srv, hits := pagedServer(t, "")
		it := NewClient(srv.URL).SEPsIterator(ctx, SEPsFilter{})
		if it.Page() != nil || it.SEPs() != nil {
			t.Fatal("iterator must be empty before Next")
		}
		n := 0
		for it.Next() {
			n += len(it.SEPs())
			if it.Page() == nil {
				t.Fatal("no page")
			}
		}
		if it.Err() != nil || n != 3 || hits.Load() != 3 {
			t.Fatalf("n %d hits %d err %v", n, hits.Load(), it.Err())
		}
		if it.Next() {
			t.Fatal("exhausted iterator advanced")
		}
	})
}

func TestIteratorsStopAndReportErrors(t *testing.T) {
	ctx := context.Background()
	// The second page is a 500. One attempt: this checks how the iterator
	// stops on an error, not the retries (#366), which client_test.go covers.
	noRetry := WithRetry(RetryConfig{MaxAttempts: 1})
	check := func(t *testing.T, next func() bool, errf func() error) {
		t.Helper()
		if !next() {
			t.Fatal("first page should succeed")
		}
		if next() {
			t.Fatal("second page should fail")
		}
		var apiErr *APIError
		if !errors.As(errf(), &apiErr) || apiErr.Code != "internal" {
			t.Fatalf("Err() = %v", errf())
		}
		if next() {
			t.Fatal("iterator must stay stopped after an error")
		}
	}
	t.Run("ContractsIterator", func(t *testing.T) {
		srv, _ := pagedServer(t, "p2")
		it := NewClient(srv.URL, noRetry).ContractsIterator(ctx, ContractsFilter{Limit: 1})
		check(t, it.Next, it.Err)
	})
	t.Run("HistoryIterator", func(t *testing.T) {
		srv, _ := pagedServer(t, "p2")
		it := NewClient(srv.URL, noRetry).HistoryIterator(ctx, "C", 1)
		check(t, it.Next, it.Err)
	})
	t.Run("SEPsIterator", func(t *testing.T) {
		srv, _ := pagedServer(t, "p2")
		it := NewClient(srv.URL, noRetry).SEPsIterator(ctx, SEPsFilter{Limit: 1})
		check(t, it.Next, it.Err)
	})
}

func TestIteratorsStopOnEmptyPage(t *testing.T) {
	srv, _ := stubServer(t, 200, `{"contracts":[],"history":[],"seps":[],"next_cursor":"more"}`)
	c := NewClient(srv.URL)
	ctx := context.Background()
	if c.ContractsIterator(ctx, ContractsFilter{}).Next() {
		t.Error("contracts: empty page must end iteration")
	}
	if c.HistoryIterator(ctx, "C", 10).Next() {
		t.Error("history: empty page must end iteration")
	}
	if c.SEPsIterator(ctx, SEPsFilter{}).Next() {
		t.Error("seps: empty page must end iteration")
	}
}

func TestIteratorsStopOnCancelledContext(t *testing.T) {
	srv, _ := pagedServer(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c := NewClient(srv.URL)
	for name, it := range map[string]interface {
		Next() bool
		Err() error
	}{
		"contracts": c.ContractsIterator(ctx, ContractsFilter{}),
		"history":   c.HistoryIterator(ctx, "C", 1),
		"seps":      c.SEPsIterator(ctx, SEPsFilter{}),
	} {
		if it.Next() || !errors.Is(it.Err(), context.Canceled) {
			t.Errorf("%s: Next must be false with context.Canceled, got %v", name, it.Err())
		}
	}
}

func TestUpgradesStreamEvents(t *testing.T) {
	ctx := context.Background()
	stream := func(t *testing.T, body string) []VersionChange {
		t.Helper()
		srv, _ := stubServer(t, 200, body)
		var got []VersionChange
		err := NewClient(srv.URL, WithNetwork("testnet")).UpgradesStream(ctx, 5, func(v VersionChange) error {
			got = append(got, v)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	t.Run("delivers events and ignores comments, ids and other fields", func(t *testing.T) {
		got := stream(t, ": keep-alive\r\nid: 7\r\nevent: upgrade\r\nretry: 100\r\ndata: {\"contract_id\":\"C1\",\"ledger\":7}\r\n\r\ndata: {\"contract_id\":\"C2\",\"ledger\":8}\n\n")
		if len(got) != 2 || got[0].ContractID != "C1" || got[1].Ledger != 8 {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("joins multi-line data", func(t *testing.T) {
		got := stream(t, "data: {\"contract_id\":\ndata: \"C3\"}\n\n")
		if len(got) != 1 || got[0].ContractID != "C3" {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("skips a malformed event and keeps going", func(t *testing.T) {
		got := stream(t, "data: {not json\n\ndata: {\"contract_id\":\"C4\"}\n\n")
		if len(got) != 1 || got[0].ContractID != "C4" {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("delivers a final event with no trailing blank line", func(t *testing.T) {
		got := stream(t, "data: {\"contract_id\":\"C5\"}")
		if len(got) != 1 || got[0].ContractID != "C5" {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("drops a malformed final event", func(t *testing.T) {
		if got := stream(t, "data: {oops"); len(got) != 0 {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("sends since and the network header", func(t *testing.T) {
		srv, last := stubServer(t, 200, "")
		if err := NewClient(srv.URL, WithNetwork("testnet")).UpgradesStream(ctx, 5, func(VersionChange) error { return nil }); err != nil {
			t.Fatal(err)
		}
		r := last.Load()
		if r.URL.Query().Get("since") != "5" || r.Header.Get("network") != "testnet" || r.Header.Get("Accept") != "text/event-stream" {
			t.Fatalf("request %s headers %v", r.URL, r.Header)
		}
	})
	t.Run("a handler error stops the stream and is returned", func(t *testing.T) {
		srv, _ := stubServer(t, 200, "data: {\"contract_id\":\"C1\"}\n\ndata: {\"contract_id\":\"C2\"}\n\n")
		boom := errors.New("handler stop")
		calls := 0
		err := NewClient(srv.URL).UpgradesStream(ctx, 0, func(VersionChange) error { calls++; return boom })
		if !errors.Is(err, boom) || calls != 1 {
			t.Fatalf("err %v calls %d", err, calls)
		}
	})
}

type failingReader struct{ err error }

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }

func TestParseSSEReadError(t *testing.T) {
	boom := errors.New("connection reset")
	if err := parseSSE(failingReader{boom}, func(VersionChange) error { return nil }); !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
}

func TestIntsToCSV(t *testing.T) {
	tests := []struct {
		name string
		in   []int
		want string
	}{
		{"empty", nil, ""},
		{"one", []int{41}, "41"},
		{"many keep order", []int{47, 41, 1}, "47,41,1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := intsToCSV(tt.in); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}
