// Command rpccount forwards JSON-RPC requests to a Stellar RPC endpoint and
// counts them, so the request figures in docs/operating-at-scale.md are
// measured rather than worked out from batch sizes.
//
// Point sep47idx at it with --rpc-url and stop it with Ctrl-C (or SIGTERM);
// it then writes one JSON summary: requests per method, HTTP statuses and
// bytes in each direction. With -every, it also rewrites -out on that
// interval, so a long follow run can be read while it is still going.
//
// Usage:
//
//	rpccount -listen 127.0.0.1:8546 -upstream https://mainnet.sorobanrpc.com -out counts.json
//	sep47idx sync --network mainnet --rpc-url http://127.0.0.1:8546 --seed mainnet-contracts.csv
//
// It parses only the "method" field of each request body, forwards the bytes
// unchanged and never logs bodies. It listens on loopback by default.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"sync"
	"syscall"
	"time"
)

// maxBody bounds a request body read to find its method. sep47idx sends at
// most 200 ledger keys per getLedgerEntries call, far below this.
const maxBody = 8 << 20

type counter struct {
	mu       sync.Mutex
	started  time.Time
	methods  map[string]int64
	statuses map[int]int64
	reqBytes int64
	resBytes int64
}

// Summary is the JSON rpccount writes.
type Summary struct {
	Upstream      string           `json:"upstream"`
	Started       string           `json:"started"`
	Elapsed       string           `json:"elapsed"`
	Requests      int64            `json:"requests"`
	Methods       map[string]int64 `json:"methods"`
	Statuses      map[string]int64 `json:"http_statuses"`
	RequestBytes  int64            `json:"request_bytes"`
	ResponseBytes int64            `json:"response_bytes"`
}

func (c *counter) summary(upstream string) Summary {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := Summary{Upstream: upstream, Started: c.started.UTC().Format(time.RFC3339),
		Elapsed: time.Since(c.started).Round(time.Second).String(),
		Methods: map[string]int64{}, Statuses: map[string]int64{},
		RequestBytes: c.reqBytes, ResponseBytes: c.resBytes}
	for m, n := range c.methods {
		s.Methods[m] = n
		s.Requests += n
	}
	codes := make([]int, 0, len(c.statuses))
	for code := range c.statuses {
		codes = append(codes, code)
	}
	sort.Ints(codes)
	for _, code := range codes {
		s.Statuses[fmt.Sprint(code)] = c.statuses[code]
	}
	return s
}

// methodOf returns the JSON-RPC method of a single request, or "batch" for a
// JSON array and "unparsed" for anything else.
func methodOf(body []byte) string {
	trimmed := bytes.TrimLeft(body, " \t\r\n")
	if len(trimmed) > 0 && trimmed[0] == '[' {
		return "batch"
	}
	var req struct {
		Method string `json:"method"`
	}
	if json.Unmarshal(body, &req) != nil || req.Method == "" {
		return "unparsed"
	}
	return req.Method
}

type countingBody struct {
	io.ReadCloser
	c *counter
}

func (b countingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.c.mu.Lock()
	b.c.resBytes += int64(n)
	b.c.mu.Unlock()
	return n, err
}

func newHandler(upstream *url.URL, c *counter) http.Handler {
	proxy := &httputil.ReverseProxy{Rewrite: func(r *httputil.ProxyRequest) {
		r.SetURL(upstream)
		r.Out.Host = upstream.Host
	}}
	proxy.ModifyResponse = func(res *http.Response) error {
		c.mu.Lock()
		c.statuses[res.StatusCode]++
		c.mu.Unlock()
		res.Body = countingBody{ReadCloser: res.Body, c: c}
		return nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		if err != nil || len(body) > maxBody {
			http.Error(w, "request body too large or unreadable", http.StatusRequestEntityTooLarge)
			return
		}
		c.mu.Lock()
		c.methods[methodOf(body)]++
		c.reqBytes += int64(len(body))
		c.mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		proxy.ServeHTTP(w, r)
	})
}

func writeSummary(path string, s Summary) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if path == "" {
		_, err = os.Stdout.Write(b)
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func main() {
	listen := flag.String("listen", "127.0.0.1:8546", "address to listen on")
	up := flag.String("upstream", "", "RPC URL to forward to (required)")
	out := flag.String("out", "", "file for the JSON summary (default stdout)")
	every := flag.Duration("every", 0, "also rewrite -out on this interval (0: only at exit)")
	flag.Parse()
	u, err := url.Parse(*up)
	if *up == "" || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "rpccount: -upstream must be an http or https URL")
		os.Exit(2)
	}
	c := &counter{started: time.Now(), methods: map[string]int64{}, statuses: map[int]int64{}}
	srv := &http.Server{Addr: *listen, Handler: newHandler(u, c), ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if *every > 0 && *out != "" {
		go func() {
			t := time.NewTicker(*every)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					if err := writeSummary(*out, c.summary(u.String())); err != nil {
						fmt.Fprintf(os.Stderr, "rpccount: %v\n", err)
					}
				}
			}
		}()
	}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut) // exiting either way
	}()
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(os.Stderr, "rpccount: %v\n", err)
		os.Exit(1)
	}
	if err := writeSummary(*out, c.summary(u.String())); err != nil {
		fmt.Fprintf(os.Stderr, "rpccount: %v\n", err)
		os.Exit(1)
	}
}
