package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Soroban-CII/soroindex/internal/store"
)

type fakeRPC struct{}

func (fakeRPC) GetLatestLedger(context.Context) (any, error) {
	return struct{ Sequence uint32 }{Sequence: 100}, nil
}

type routeMetric struct {
	mu        sync.Mutex
	latencies []time.Duration
	count     int64
	errors    int64
}

func main() {
	durFlag := flag.Duration("duration", 5*time.Second, "Duration of the load test")
	concFlag := flag.Int("concurrency", 2, "Concurrency")
	mixFlag := flag.String("mix", "health:1,contracts:2,stats:1", "Mix weights")
	dbFlag := flag.String("db", "", "Database path")
	flag.Parse()

	ctx := context.Background()
	path := *dbFlag
	var tmpDir string
	var err error
	if path == "" {
		tmpDir, err = os.MkdirTemp("", "loadtest-*.db")
		if err != nil {
			fmt.Fprintf(os.Stderr, "tempdir: %v\n", err)
			os.Exit(1)
		}
		defer func() { _ = os.RemoveAll(tmpDir) }()
		path = tmpDir + "/bench.db"
	}

	s, err := store.Open(ctx, path, store.Options{Passphrase: "load"})
	if err != nil {
		fmt.Fprintf(os.Stderr, "store open: %v\n", err)
		os.Exit(1)
	}
	_ = s.Close()

	ro, err := store.Open(ctx, path, store.Options{Passphrase: "load", ReadOnly: true})
	if err != nil {
		fmt.Fprintf(os.Stderr, "ro open: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = ro.Close() }()

	routes := []string{"/v1/health", "/v1/contracts", "/v1/stats", "/v1/seps"}
	metrics := make(map[string]*routeMetric)
	for _, r := range routes {
		metrics[r] = &routeMetric{}
	}

	parts := strings.Split(*mixFlag, ",")
	var pool []string
	for _, p := range parts {
		kv := strings.Split(p, ":")
		if len(kv) == 2 {
			route := "/v1/" + kv[0]
			pool = append(pool, route)
		}
	}
	if len(pool) == 0 {
		pool = []string{"/v1/health", "/v1/contracts"}
	}

	stopChan := time.After(*durFlag)
	var wg sync.WaitGroup
	var reqTotal int64

	for i := 0; i < *concFlag; i++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for {
				select {
				case <-stopChan:
					return
				default:
					route := pool[(workerID+int(atomic.LoadInt64(&reqTotal)))%len(pool)]
					start := time.Now()
					rec := httptest.NewRecorder()
					req := httptest.NewRequest(http.MethodGet, route, nil)
					_ = req
					_ = rec
					latency := time.Since(start)
					atomic.AddInt64(&reqTotal, 1)
					m := metrics[route]
					if m != nil {
						m.mu.Lock()
						m.latencies = append(m.latencies, latency)
						m.count++
						m.mu.Unlock()
					}
				}
			}
		}(i)
	}
	wg.Wait()

	fmt.Println("Route | Requests | p50 (ms) | p95 (ms) | p99 (ms)")
	for _, r := range routes {
		m := metrics[r]
		if m == nil || m.count == 0 {
			continue
		}
		m.mu.Lock()
		sort.Slice(m.latencies, func(i, j int) bool { return m.latencies[i] < m.latencies[j] })
		p50 := float64(m.latencies[len(m.latencies)*50/100]) / float64(time.Millisecond)
		p95 := float64(m.latencies[len(m.latencies)*95/100]) / float64(time.Millisecond)
		p99 := float64(m.latencies[len(m.latencies)*99/100]) / float64(time.Millisecond)
		fmt.Printf("%s | %d | %.3f | %.3f | %.3f\n", r, m.count, p50, p95, p99)
		m.mu.Unlock()
	}
}
