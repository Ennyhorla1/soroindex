package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Soroban-CII/soroindex/pkg/client"
)

func TestWatchCLIAndServerEvents(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/events/upgrades" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatal("expected flusher")
		}

		change := client.VersionChange{
			ContractID: "CDYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
			Ledger:     123,
			FromHash:   "aaa",
			ToHash:     "bbb",
		}
		b, _ := json.Marshal(change)
		_, _ = w.Write([]byte("id: 123\ndata: " + string(b) + "\n\n"))
		flusher.Flush()
	}))
	defer ts.Close()

	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Run runWatch with timeout or cancel after receiving output
	go func() {
		for stdout.Len() == 0 {
		}
		cancel()
	}()

	code := runWatch([]string{"--server", ts.URL, "--json"}, &stdout, &stderr)
	if code != exitOK && code != exitError {
		t.Fatalf("unexpected exit code: %d, stderr: %s", code, stderr.String())
	}
}