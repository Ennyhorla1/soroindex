package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/store"
)

func TestDocumentedErrorExamples(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		path       string
		rateLimit  int
		lastLedger string
		rpc        LatestLedger
		repeat     bool
		status     int
		body       string
	}{
		{
			name:   "bad request",
			method: http.MethodGet,
			path:   "/v1/health?extra=1",
			status: http.StatusBadRequest,
			body:   `{"error":{"code":"bad_request","message":"health takes no query parameters"}}` + "\n",
		},
		{
			name:   "not found",
			method: http.MethodGet,
			path:   "/v2/contracts",
			status: http.StatusNotFound,
			body:   `{"error":{"code":"not_found","message":"endpoint not found"}}` + "\n",
		},
		{
			name:   "method not allowed",
			method: http.MethodPost,
			path:   "/v1/health",
			status: http.StatusMethodNotAllowed,
			body:   `{"error":{"code":"bad_request","message":"only GET is supported"}}` + "\n",
		},
		{
			name:      "rate limited",
			method:    http.MethodGet,
			path:      "/v1/stats",
			rateLimit: 1,
			repeat:    true,
			status:    http.StatusTooManyRequests,
			body:      `{"error":{"code":"rate_limited","message":"request limit exceeded"}}` + "\n",
		},
		{
			name:       "internal server error",
			method:     http.MethodGet,
			path:       "/v1/health",
			lastLedger: "not-a-ledger",
			status:     http.StatusInternalServerError,
			body:       `{"error":{"code":"internal","message":"invalid sync progress"}}` + "\n",
		},
		{
			name:   "service unavailable",
			method: http.MethodGet,
			path:   "/v1/health",
			rpc:    tip{err: errors.New("private RPC failure")},
			status: http.StatusServiceUnavailable,
			body:   `{"error":{"code":"internal","message":"latest ledger unavailable"}}` + "\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ro := apiStore(t, func(w *store.Store) {
				if tt.lastLedger != "" {
					if err := w.SetState(context.Background(), store.KeyLastLedger, tt.lastLedger); err != nil {
						t.Fatal(err)
					}
				}
			})
			s, err := New(Options{Store: ro, Network: "testnet", RPC: tt.rpc, RateLimit: tt.rateLimit})
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(tt.method, tt.path, nil)
			request.RemoteAddr = "192.0.2.10:1234"
			if tt.repeat {
				firstRequest := httptest.NewRequest(http.MethodGet, tt.path, nil)
				firstRequest.RemoteAddr = request.RemoteAddr
				first := httptest.NewRecorder()
				s.ServeHTTP(first, firstRequest)
				if first.Code != http.StatusOK {
					t.Fatalf("first request status = %d, want 200", first.Code)
				}
			}
			response := httptest.NewRecorder()
			s.ServeHTTP(response, request)
			t.Logf("%s %s -> %d %s", tt.method, tt.path, response.Code, strings.TrimSpace(response.Body.String()))
			if response.Code != tt.status || response.Body.String() != tt.body {
				t.Fatalf("response = %d %q, want %d %q", response.Code, response.Body.String(), tt.status, tt.body)
			}
		})
	}
}
