package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestMethodOf(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`{"jsonrpc":"2.0","id":1,"method":"getLedgers","params":{}}`, "getLedgers"},
		{` [{"method":"getNetwork"}]`, "batch"},
		{`not json`, "unparsed"},
		{`{"id":1}`, "unparsed"},
	} {
		if got := methodOf([]byte(tc.body)); got != tc.want {
			t.Errorf("methodOf(%q) = %q, want %q", tc.body, got, tc.want)
		}
	}
}

func TestProxyForwardsUnchangedAndCounts(t *testing.T) {
	var seen string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seen = string(b)
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	c := &counter{started: time.Now(), methods: map[string]int64{}, statuses: map[int]int64{}}
	proxy := httptest.NewServer(newHandler(u, c))
	defer proxy.Close()
	body := `{"jsonrpc":"2.0","id":1,"method":"getLatestLedger"}`
	for i := 0; i < 3; i++ {
		res, err := http.Post(proxy.URL, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close() // fully read above
	}
	if seen != body {
		t.Fatalf("upstream saw %q, want the request unchanged", seen)
	}
	s := c.summary(up.URL)
	if s.Requests != 3 || s.Methods["getLatestLedger"] != 3 || s.Statuses["200"] != 3 {
		t.Fatalf("summary = %+v", s)
	}
	if s.RequestBytes != int64(3*len(body)) || s.ResponseBytes != 3*36 {
		t.Fatalf("bytes = %d/%d", s.RequestBytes, s.ResponseBytes)
	}
}
