package api

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"
)

// RequestIDHeader carries the ID the server assigned to a request. Incoming
// values are ignored, so a caller cannot put its own text into the logs.
const RequestIDHeader = "X-Request-ID"

// MetricsPath is where Options.Metrics exposes the Prometheus text format.
const MetricsPath = "/metrics"

// latencyBuckets are the fixed upper bounds, in seconds, of every route's
// latency histogram. They end below the 15 s request deadline.
var latencyBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// unmatchedRoute labels requests that were rejected before routing (bad
// network, rate limit, wrong method). A fixed label keeps the metric
// cardinality bounded whatever paths clients send.
const unmatchedRoute = "unmatched"

// noNetwork labels requests answered before a network was selected (a
// missing or unknown network parameter, a preflight, a wrong method). With
// it, the network label only ever holds a served network's name or this
// constant, never text a client sent.
const noNetwork = "none"

// metricKey is one labelled series: the route pattern and the network.
type metricKey struct {
	route, network string
}

type routeStats struct {
	counts []uint64 // per latencyBuckets entry, not cumulative
	over   uint64   // slower than the last bucket
	sum    float64
	total  uint64
	byCode map[int]uint64
}

type metrics struct {
	mu     sync.Mutex
	routes map[metricKey]*routeStats
}

func (m *metrics) observe(route, network string, status int, d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.routes == nil {
		m.routes = map[metricKey]*routeStats{}
	}
	key := metricKey{route: route, network: network}
	rs := m.routes[key]
	if rs == nil {
		rs = &routeStats{counts: make([]uint64, len(latencyBuckets)), byCode: map[int]uint64{}}
		m.routes[key] = rs
	}
	secs := d.Seconds()
	placed := false
	for i, le := range latencyBuckets {
		if secs <= le {
			rs.counts[i]++
			placed = true
			break
		}
	}
	if !placed {
		rs.over++
	}
	rs.sum += secs
	rs.total++
	rs.byCode[status]++
}

// write renders the Prometheus text exposition format, series (route, then
// network) and codes in sorted order so the output is stable.
func (m *metrics) write(w io.Writer) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	routes := make([]metricKey, 0, len(m.routes))
	for k := range m.routes {
		routes = append(routes, k)
	}
	sort.Slice(routes, func(i, j int) bool {
		if routes[i].route != routes[j].route {
			return routes[i].route < routes[j].route
		}
		return routes[i].network < routes[j].network
	})
	if _, err := fmt.Fprint(w, "# HELP soroindex_http_requests_total HTTP requests by route pattern, network and status code.\n# TYPE soroindex_http_requests_total counter\n"); err != nil {
		return err
	}
	for _, r := range routes {
		rs := m.routes[r]
		codes := make([]int, 0, len(rs.byCode))
		for c := range rs.byCode {
			codes = append(codes, c)
		}
		sort.Ints(codes)
		for _, c := range codes {
			if _, err := fmt.Fprintf(w, "soroindex_http_requests_total{route=%q,network=%q,code=\"%d\"} %d\n", r.route, r.network, c, rs.byCode[c]); err != nil {
				return err
			}
		}
	}
	if _, err := fmt.Fprint(w, "# HELP soroindex_http_request_duration_seconds HTTP request latency by route pattern and network.\n# TYPE soroindex_http_request_duration_seconds histogram\n"); err != nil {
		return err
	}
	for _, r := range routes {
		rs := m.routes[r]
		var cum uint64
		for i, le := range latencyBuckets {
			cum += rs.counts[i]
			if _, err := fmt.Fprintf(w, "soroindex_http_request_duration_seconds_bucket{route=%q,network=%q,le=\"%s\"} %d\n", r.route, r.network, strconv.FormatFloat(le, 'g', -1, 64), cum); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(w, "soroindex_http_request_duration_seconds_bucket{route=%q,network=%q,le=\"+Inf\"} %d\nsoroindex_http_request_duration_seconds_sum{route=%q,network=%q} %s\nsoroindex_http_request_duration_seconds_count{route=%q,network=%q} %d\n",
			r.route, r.network, rs.total, r.route, r.network, strconv.FormatFloat(rs.sum, 'g', -1, 64), r.route, r.network, rs.total); err != nil {
			return err
		}
	}
	return nil
}

// statusWriter records the status for the access log and metrics. It keeps
// http.Flusher so the upgrade stream still flushes.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(p)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func newRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "unavailable"
	}
	return hex.EncodeToString(b[:])
}

// ServeHTTP assigns a request ID, serves the request, then writes one access
// log line and records the route's metrics. The line has the method, route
// pattern, status, duration and ID only: never the query string (it can hold
// cursors) and never a request body.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	id := newRequestID()
	w.Header().Set(RequestIDHeader, id)
	if s.options.Metrics && r.Method == http.MethodGet && r.URL.Path == MetricsPath {
		w.Header().Set("Cache-Control", cacheNoStore)
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_ = s.metrics.write(w) // connection errors cannot be reported after headers
		_, _ = fmt.Fprintf(w, "# HELP soroindex_open_streams Upgrade streams (GET /v1/events/upgrades) open now.\n# TYPE soroindex_open_streams gauge\nsoroindex_open_streams %d\n", s.streams.open())
		return
	}
	sw := &statusWriter{ResponseWriter: w}
	route, network := s.dispatch(sw, r)
	status := sw.status
	if status == 0 {
		status = http.StatusOK
	}
	if route == "" {
		route = unmatchedRoute
	}
	if network == "" {
		network = noNetwork
	}
	d := time.Since(start)
	if s.options.Metrics {
		s.metrics.observe(route, network, status, d)
	}
	logger := s.options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.LogAttrs(r.Context(), slog.LevelInfo, "request",
		slog.String("request_id", id), slog.String("method", r.Method), slog.String("route", route), slog.String("network", network),
		slog.Int("status", status), slog.Float64("duration_ms", float64(d.Microseconds())/1000))
}
