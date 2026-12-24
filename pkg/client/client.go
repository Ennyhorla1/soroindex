// Package client provides a typed Go client for the sep47idx /v1 HTTP API.
package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// RetryConfig controls how the client retries 429 and 5xx responses.
// A zero RetryConfig disables retries.
type RetryConfig struct {
	// MaxAttempts is the total number of attempts (1 = no retry).  Default 4.
	MaxAttempts int
	// BaseDelay is the initial backoff before the first retry.  Default 500ms.
	BaseDelay time.Duration
	// MaxDelay caps the computed backoff.  Default 30s.
	MaxDelay time.Duration
}

func (r RetryConfig) withDefaults() RetryConfig {
	if r.MaxAttempts == 0 {
		r.MaxAttempts = 4
	}
	if r.BaseDelay == 0 {
		r.BaseDelay = 500 * time.Millisecond
	}
	if r.MaxDelay == 0 {
		r.MaxDelay = 30 * time.Second
	}
	return r
}

// Client is a typed HTTP client for the sep47idx API.
type Client struct {
	baseURL     string
	httpClient  *http.Client
	network     string
	retry       RetryConfig
	etag        string // cached ETag for conditional requests
	cachedBody  []byte // cached response body for 304 returns
	lastEventID string // Last-Event-ID header value for upgrades stream resume
}

// Option configures the Client.
type Option func(*Client)

// WithHTTPClient sets a custom HTTP client.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		c.httpClient = hc
	}
}

// WithTimeout sets the request timeout.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) {
		if c.httpClient == nil {
			c.httpClient = &http.Client{Timeout: d}
		} else {
			c.httpClient.Timeout = d
		}
	}
}

// WithNetwork sets the default network for multi-network servers.
func WithNetwork(n string) Option {
	return func(c *Client) {
		c.network = n
	}
}

// WithETag sets an ETag for conditional requests. The client will send
// If-None-Match with this value on subsequent requests. If the server
// responds with 304 Not Modified, the client returns the cached body.
func WithETag(etag string) Option {
	return func(c *Client) {
		c.etag = etag
	}
}

// WithLastEventID sets the Last-Event-ID header value for upgrades stream
// resume. The header takes precedence over the `since` query parameter.
func WithLastEventID(lastEventID string) Option {
	return func(c *Client) {
		c.lastEventID = lastEventID
	}
}

// WithRetry configures Retry-After-aware retries for 429 and 5xx responses.
// A zero RetryConfig disables retries (MaxAttempts = 0).
func WithRetry(cfg RetryConfig) Option {
	return func(c *Client) {
		c.retry = cfg
	}
}

// NewClient creates a new API client.
// baseURL should be the root URL of the server, e.g. "http://localhost:8080".
// By default retries are enabled (up to 4 attempts with exponential backoff).
// Disable retries with WithRetry(RetryConfig{MaxAttempts: 1}).
func NewClient(baseURL string, opts ...Option) *Client {
	c := &Client{
		baseURL: strings.TrimSuffix(baseURL, "/"),
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
		retry: RetryConfig{}.withDefaults(),
	}
	for _, opt := range opts {
		opt(c)
	}
	// If WithRetry was called with a zero MaxAttempts, treat as disabled.
	if c.retry.MaxAttempts == 0 {
		c.retry.MaxAttempts = 1
	}
	return c
}

// doRequest executes an HTTP request and decodes the JSON response.
// For non-2xx responses (except 304) it returns an APIError. On 429 or 5xx
// it retries up to c.retry.MaxAttempts times, honouring the Retry-After and
// RateLimit-Reset headers when present. If the client has a cached ETag and
// the server returns 304, the cached body is returned instead. After a
// successful 2xx response, the ETag and body are cached for future
// conditional requests.
func (c *Client) doRequest(ctx context.Context, method, path string, query url.Values, result any) error {
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}

	cfg := c.retry.withDefaults()
	var lastErr error
	for attempt := 0; attempt < cfg.MaxAttempts; attempt++ {
		if attempt > 0 {
			delay := retryDelay(cfg, attempt, lastErr)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(delay):
			}
		}

		req, err := http.NewRequestWithContext(ctx, method, u, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/json")
		if c.network != "" {
			q := req.URL.Query()
			q.Set("network", c.network)
			req.URL.RawQuery = q.Encode()
		}
		// Add If-None-Match header if the client has a cached ETag.
		if c.etag != "" {
			req.Header.Set("If-None-Match", c.etag)
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return err
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			return err
		}

		// Handle 304 Not Modified: return the cached body if available.
		if resp.StatusCode == http.StatusNotModified {
			if c.cachedBody != nil {
				// Cached body is available; unmarshal it into result if possible.
				if result != nil {
					if err := json.Unmarshal(c.cachedBody, result); err != nil {
						return fmt.Errorf("decode cached response: %w", err)
					}
				}
				return nil
			}
			// No cached body; treat as an error.
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body))
		}

		if resp.StatusCode >= 400 {
			var errResp ErrorResponse
			if json.Unmarshal(body, &errResp) == nil && errResp.Error.Code != "" {
				apiErr := &errResp.Error
				if isRetryable(resp.StatusCode) && attempt+1 < cfg.MaxAttempts {
					lastErr = &retryableError{cause: apiErr, header: resp.Header}
					continue
				}
				return apiErr
			}
			httpErr := fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body))
			if isRetryable(resp.StatusCode) && attempt+1 < cfg.MaxAttempts {
				lastErr = &retryableError{cause: httpErr, header: resp.Header}
				continue
			}
			return httpErr
		}

		// Cache the ETag and body for future conditional requests.
		if resp.Header.Get("ETag") != "" {
			c.etag = resp.Header.Get("ETag")
			c.cachedBody = body
		}

		if result != nil {
			if err := json.Unmarshal(body, result); err != nil {
				return fmt.Errorf("decode response: %w", err)
			}
		}
		return nil
	}
	if re, ok := lastErr.(*retryableError); ok {
		return re.cause
	}
	return lastErr
}

// isRetryable reports whether an HTTP status code warrants a retry.
func isRetryable(status int) bool {
	return status == http.StatusTooManyRequests || status >= 500
}

// retryableError wraps a transient error together with the response headers
// so retryDelay can read Retry-After / RateLimit-Reset.
type retryableError struct {
	cause  error
	header http.Header
}

func (e *retryableError) Error() string { return e.cause.Error() }
func (e *retryableError) Unwrap() error { return e.cause }

// retryDelay returns the backoff duration for the given attempt number.
// It honours the Retry-After and RateLimit-Reset headers carried in err when
// they are present and reasonable; otherwise it falls back to exponential
// backoff with ±10% jitter.
func retryDelay(cfg RetryConfig, attempt int, err error) time.Duration {
	if re, ok := err.(*retryableError); ok {
		// Retry-After: <seconds>
		if s := re.header.Get("Retry-After"); s != "" {
			if secs, parseErr := strconv.ParseFloat(s, 64); parseErr == nil && secs > 0 {
				d := time.Duration(secs * float64(time.Second))
				if d > cfg.MaxDelay {
					d = cfg.MaxDelay
				}
				return d
			}
		}
		// RateLimit-Reset: <unix timestamp>
		if s := re.header.Get("RateLimit-Reset"); s != "" {
			if ts, parseErr := strconv.ParseInt(s, 10, 64); parseErr == nil {
				d := time.Until(time.Unix(ts, 0))
				if d > 0 && d <= cfg.MaxDelay {
					return d
				}
			}
		}
	}
	// Exponential backoff: base * 2^(attempt-1) with ±10% jitter.
	exp := math.Pow(2, float64(attempt-1))
	d := time.Duration(float64(cfg.BaseDelay) * exp)
	if d > cfg.MaxDelay {
		d = cfg.MaxDelay
	}
	jitter := time.Duration(float64(d) * 0.1 * (2*rand.Float64() - 1)) // #nosec G404 -- backoff jitter, not a secret
	return d + jitter
}

// --- /v1/contracts ---

// ContractsFilter holds filter parameters for the contracts endpoint.
type ContractsFilter struct {
	Implements     []int    // AND list of SEP numbers
	ImplementsAny  []int    // OR list of SEP numbers
	Tier           string   // declared, inferred, verified, protocol
	Kind           string   // wasm, wasm_ref, sac
	Archived       *bool    // nil = live only, true = archived only, false = live only
	ExecRefOwner   string   // filter by executable reference owner contract ID
	Limit          int      // page size (1-500)
	Cursor         string   // opaque cursor from previous page
	ExpiringBefore int      // only contracts whose live_until_ledger is less than this ledger
	IDs            []string // comma-separated contract IDs (at most 100)
}

// ContractsPage is the response from the contracts endpoint.
type ContractsPage Page

// Contracts returns a single page of contracts matching the filter.
func (c *Client) Contracts(ctx context.Context, f ContractsFilter) (*ContractsPage, error) {
	q := url.Values{}
	if len(f.Implements) > 0 {
		q.Set("implements", intsToCSV(f.Implements))
	}
	if len(f.ImplementsAny) > 0 {
		q.Set("implements_any", intsToCSV(f.ImplementsAny))
	}
	if f.Tier != "" {
		q.Set("tier", f.Tier)
	}
	if f.Kind != "" {
		q.Set("kind", f.Kind)
	}
	if f.Archived != nil {
		if *f.Archived {
			q.Set("archived", "true")
		} else {
			q.Set("archived", "false")
		}
	}
	if f.ExecRefOwner != "" {
		q.Set("exec_ref_owner", f.ExecRefOwner)
	}
	if f.Limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", f.Limit))
	}
	if f.Cursor != "" {
		q.Set("cursor", f.Cursor)
	}
	if f.ExpiringBefore != 0 {
		q.Set("expiring_before", fmt.Sprintf("%d", f.ExpiringBefore))
	}
	if len(f.IDs) > 0 {
		q.Set("ids", strings.Join(f.IDs, ","))
	}
	var page ContractsPage
	if err := c.doRequest(ctx, "GET", "/v1/contracts", q, &page); err != nil {
		return nil, err
	}
	return &page, nil
}

// ContractsIterator returns an iterator that follows cursors until done.
// The iterator stops on context cancellation or when there are no more pages.
func (c *Client) ContractsIterator(ctx context.Context, f ContractsFilter) *ContractsIterator {
	// Copy the filter to avoid mutating the original.
	filter := f
	if filter.Limit == 0 {
		filter.Limit = 50
	}
	return &ContractsIterator{
		client: c,
		ctx:    ctx,
		filter: filter,
	}
}

// ContractsIterator iterates over all pages of contracts.
type ContractsIterator struct {
	client    *Client
	ctx       context.Context
	filter    ContractsFilter
	page      *ContractsPage
	err       error
	exhausted bool
}

// Next advances to the next page and returns true if there are contracts.
func (it *ContractsIterator) Next() bool {
	if it.err != nil || it.exhausted {
		return false
	}
	if it.page != nil && it.page.NextCursor == nil {
		it.exhausted = true
		return false
	}
	if it.page != nil && it.page.NextCursor != nil {
		it.filter.Cursor = *it.page.NextCursor
	}
	page, err := it.client.Contracts(it.ctx, it.filter)
	if err != nil {
		it.err = err
		return false
	}
	it.page = page
	if len(page.Contracts) == 0 {
		it.exhausted = true
		return false
	}
	return true
}

// Page returns the current page.
func (it *ContractsIterator) Page() *ContractsPage {
	return it.page
}

// Contracts returns the contracts from the current page.
func (it *ContractsIterator) Contracts() []ContractSummary {
	if it.page == nil {
		return nil
	}
	return it.page.Contracts
}

// Err returns any error that occurred during iteration.
func (it *ContractsIterator) Err() error {
	return it.err
}

// --- /v1/contracts?ids=... (bulk lookup) ---

// LookupContracts returns summaries for a list of contract IDs.
func (c *Client) LookupContracts(ctx context.Context, ids []string) (*Lookup, error) {
	if len(ids) == 0 {
		return nil, errors.New("ids list cannot be empty")
	}
	q := url.Values{}
	q.Set("ids", strings.Join(ids, ","))
	var lookup Lookup
	if err := c.doRequest(ctx, "GET", "/v1/contracts", q, &lookup); err != nil {
		return nil, err
	}
	return &lookup, nil
}

// --- /v1/contracts/{id} ---

// GetContract returns the detail for a single contract.
func (c *Client) GetContract(ctx context.Context, id string) (*ContractDetail, error) {
	var detail ContractDetail
	if err := c.doRequest(ctx, "GET", "/v1/contracts/"+id, nil, &detail); err != nil {
		return nil, err
	}
	return &detail, nil
}

// --- /v1/contracts/{id}/history ---

// HistoryPage is the response from the history endpoint.
type HistoryPage HistoryDetail

// GetHistory returns a single page of contract history.
func (c *Client) GetHistory(ctx context.Context, id string, limit int, cursor string) (*HistoryPage, error) {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", limit))
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	var page HistoryPage
	if err := c.doRequest(ctx, "GET", "/v1/contracts/"+id+"/history", q, &page); err != nil {
		return nil, err
	}
	return &page, nil
}

// HistoryIterator returns an iterator for contract history pages.
func (c *Client) HistoryIterator(ctx context.Context, id string, limit int) *HistoryIterator {
	if limit == 0 {
		limit = 50
	}
	return &HistoryIterator{
		client: c,
		ctx:    ctx,
		id:     id,
		limit:  limit,
	}
}

// HistoryIterator iterates over all pages of contract history.
type HistoryIterator struct {
	client    *Client
	ctx       context.Context
	id        string
	limit     int
	cursor    string
	page      *HistoryPage
	err       error
	exhausted bool
}

// Next advances to the next page and returns true if there are versions.
func (it *HistoryIterator) Next() bool {
	if it.err != nil || it.exhausted {
		return false
	}
	if it.page != nil && it.page.NextCursor == nil {
		it.exhausted = true
		return false
	}
	if it.page != nil && it.page.NextCursor != nil {
		it.cursor = *it.page.NextCursor
	}
	page, err := it.client.GetHistory(it.ctx, it.id, it.limit, it.cursor)
	if err != nil {
		it.err = err
		return false
	}
	it.page = page
	if len(page.History) == 0 {
		it.exhausted = true
		return false
	}
	return true
}

// Page returns the current page.
func (it *HistoryIterator) Page() *HistoryPage {
	return it.page
}

// History returns the history versions from the current page.
func (it *HistoryIterator) History() []HistoryVersion {
	if it.page == nil {
		return nil
	}
	return it.page.History
}

// Err returns any error that occurred during iteration.
func (it *HistoryIterator) Err() error {
	return it.err
}

// --- /v1/wasm/{hash} ---

// WasmFilter holds filter parameters for the wasm endpoint.
type WasmFilter struct {
	Limit  int    // page size (1-500)
	Cursor string // opaque cursor from previous page
}

// GetWasm returns parsed Wasm metadata and a page of contracts using it.
func (c *Client) GetWasm(ctx context.Context, hash string, f WasmFilter) (*WasmDetail, error) {
	q := url.Values{}
	if f.Limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", f.Limit))
	}
	if f.Cursor != "" {
		q.Set("cursor", f.Cursor)
	}
	var detail WasmDetail
	if err := c.doRequest(ctx, "GET", "/v1/wasm/"+hash, q, &detail); err != nil {
		return nil, err
	}
	return &detail, nil
}

// --- /v1/seps ---

// SEPsFilter holds filter parameters for the seps endpoint.
type SEPsFilter struct {
	Limit  int    // page size (1-500)
	Cursor string // opaque cursor from previous page
}

// GetSEPs returns a single page of SEP counts.
func (c *Client) GetSEPs(ctx context.Context, f SEPsFilter) (*SEPPage, error) {
	q := url.Values{}
	if f.Limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", f.Limit))
	}
	if f.Cursor != "" {
		q.Set("cursor", f.Cursor)
	}
	var page SEPPage
	if err := c.doRequest(ctx, "GET", "/v1/seps", q, &page); err != nil {
		return nil, err
	}
	return &page, nil
}

// SEPsIterator returns an iterator for SEP pages.
func (c *Client) SEPsIterator(ctx context.Context, f SEPsFilter) *SEPsIterator {
	if f.Limit == 0 {
		f.Limit = 50
	}
	return &SEPsIterator{
		client: c,
		ctx:    ctx,
		filter: f,
	}
}

// SEPsIterator iterates over all pages of SEP counts.
type SEPsIterator struct {
	client    *Client
	ctx       context.Context
	filter    SEPsFilter
	page      *SEPPage
	err       error
	exhausted bool
}

// Next advances to the next page and returns true if there are SEPs.
func (it *SEPsIterator) Next() bool {
	if it.err != nil || it.exhausted {
		return false
	}
	if it.page != nil && it.page.NextCursor == nil {
		it.exhausted = true
		return false
	}
	if it.page != nil && it.page.NextCursor != nil {
		it.filter.Cursor = *it.page.NextCursor
	}
	page, err := it.client.GetSEPs(it.ctx, it.filter)
	if err != nil {
		it.err = err
		return false
	}
	it.page = page
	if len(page.SEPs) == 0 {
		it.exhausted = true
		return false
	}
	return true
}

// Page returns the current page.
func (it *SEPsIterator) Page() *SEPPage {
	return it.page
}

// SEPs returns the SEP counts from the current page.
func (it *SEPsIterator) SEPs() []SEPCounts {
	if it.page == nil {
		return nil
	}
	return it.page.SEPs
}

// Err returns any error that occurred during iteration.
func (it *SEPsIterator) Err() error {
	return it.err
}

// --- /v1/stats ---

// GetStats returns stored statistics.
func (c *Client) GetStats(ctx context.Context) (*Statistics, error) {
	var stats Statistics
	if err := c.doRequest(ctx, "GET", "/v1/stats", nil, &stats); err != nil {
		return nil, err
	}
	return &stats, nil
}

// --- /v1/stats/toolchains ---

// GetToolchains returns toolchain statistics.
func (c *Client) GetToolchains(ctx context.Context) (*ToolchainStats, error) {
	var stats ToolchainStats
	if err := c.doRequest(ctx, "GET", "/v1/stats/toolchains", nil, &stats); err != nil {
		return nil, err
	}
	return &stats, nil
}

// --- /v1/rules ---

// GetRules returns the rule files the server loaded, so a caller can record
// exactly which rules (version and SHA-256 of the file) produced the inferred
// results it reads.
func (c *Client) GetRules(ctx context.Context) (*Rules, error) {
	var rules Rules
	if err := c.doRequest(ctx, "GET", "/v1/rules", nil, &rules); err != nil {
		return nil, err
	}
	return &rules, nil
}

// --- /v1/health ---

// GetHealth returns the health check response.
func (c *Client) GetHealth(ctx context.Context) (*HealthResponse, error) {
	var health HealthResponse
	if err := c.doRequest(ctx, "GET", "/v1/health", nil, &health); err != nil {
		return nil, err
	}
	return &health, nil
}

// UpgradesStream streams contract version upgrade events via SSE.
// The context controls the lifetime of the stream. Each event is sent
// to the handler function. The handler should return quickly to avoid
// blocking the stream. If the handler returns an error, the stream stops.
// Since specifies the ledger number to start streaming from.
// If the client has a Last-Event-ID set (via WithLastEventID), it will be
// sent as a header and takes precedence over the `since` parameter.
func (c *Client) UpgradesStream(ctx context.Context, since uint32, handler func(VersionChange) error) error {
	return c.UpgradesStreamFiltered(ctx, since, UpgradeFilter{}, handler)
}

// UpgradeFilter narrows UpgradesStreamFiltered. The zero value streams every
// upgrade; set fields combine with AND. The server validates both lists and
// answers 400 for an invalid entry, more than 100 contracts, or more than 100
// SEPs.
type UpgradeFilter struct {
	// Contracts keeps only upgrades of these contracts (C… strkeys), so a
	// wallet can follow its own tokens without receiving every upgrade.
	Contracts []string
	// SEPs keeps only upgrades that change, for at least one listed SEP,
	// whether the code declares it or its inferred status.
	SEPs []int
}

// UpgradesStreamFiltered is UpgradesStream with server-side filters. The
// filters are sent on every request, including one resumed with
// WithLastEventID, so a resumed stream keeps the same selection.
func (c *Client) UpgradesStreamFiltered(ctx context.Context, since uint32, filter UpgradeFilter, handler func(VersionChange) error) error {
	q := url.Values{}
	if since > 0 && c.lastEventID == "" {
		q.Set("since", fmt.Sprintf("%d", since))
	}
	if len(filter.Contracts) > 0 {
		q.Set("contract", strings.Join(filter.Contracts, ","))
	}
	if len(filter.SEPs) > 0 {
		seps := make([]string, len(filter.SEPs))
		for i, n := range filter.SEPs {
			seps[i] = strconv.Itoa(n)
		}
		q.Set("sep", strings.Join(seps, ","))
	}
	u := c.baseURL + "/v1/events/upgrades"
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	if c.network != "" {
		req.Header.Set("network", c.network)
	}
	if c.lastEventID != "" {
		req.Header.Set("Last-Event-ID", c.lastEventID)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		var errResp ErrorResponse
		if json.Unmarshal(body, &errResp) == nil && errResp.Error.Code != "" {
			return &errResp.Error
		}
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body))
	}

	// Parse SSE events.
	return parseSSE(resp.Body, handler)
}

// maxSSELine bounds one line of the stream, so a server that never sends a
// newline cannot make the client buffer without limit.
const maxSSELine = 1 << 20

// parseSSE parses Server-Sent Events from the response body: events are
// separated by blank lines, and each has fields like "id: 123" and
// "data: {...}". It reads line by line, so an event split across several
// reads of the body is still one event.
func parseSSE(body io.Reader, handler func(VersionChange) error) error {
	var data strings.Builder
	// dispatch hands the pending event to the handler. A malformed event is
	// skipped; an error from the handler stops the stream.
	dispatch := func() error {
		defer data.Reset()
		if data.Len() == 0 {
			return nil
		}
		var change VersionChange
		if json.Unmarshal([]byte(data.String()), &change) != nil {
			return nil
		}
		return handler(change)
	}
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 0, 4096), maxSSELine)
	for sc.Scan() {
		line := strings.TrimSuffix(sc.Text(), "\r")
		switch {
		case line == "":
			if err := dispatch(); err != nil {
				return err
			}
		case strings.HasPrefix(line, "data:"):
			if data.Len() > 0 {
				data.WriteString("\n")
			}
			data.WriteString(strings.TrimSpace(line[5:]))
		}
		// "id:", "retry:", "event:" and comments are not needed: the
		// ledger is in the data, and the server sets the retry delay.
	}
	if err := sc.Err(); err != nil {
		return err
	}
	// The stream ended without a blank line after the last event.
	return dispatch()
}

// --- Helper functions ---

func intsToCSV(nums []int) string {
	if len(nums) == 0 {
		return ""
	}
	parts := make([]string, len(nums))
	for i, n := range nums {
		parts[i] = fmt.Sprintf("%d", n)
	}
	return strings.Join(parts, ",")
}
