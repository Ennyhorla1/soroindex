package fakerpc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/ingest"
	"github.com/Soroban-CII/soroindex/internal/rpc"
	"github.com/stellar/go-stellar-sdk/xdr"
)

func TestParse_RejectsMalformedScenarios(t *testing.T) {
	tests := []struct {
		name, json, wantIn string
	}{
		{"not JSON", `{`, "unexpected EOF"},
		{"trailing data", `{} {}`, "trailing data"},
		{"unknown field", `{"fautls":[]}`, `unknown field "fautls"`},
		{"unknown fault field", `{"faults":[{"method":"getLedgers","calls":"1","stauts":429}]}`, `unknown field "stauts"`},
		{"oldest after latest", `{"oldest_ledger":11,"latest_ledger":10}`, "oldest_ledger 11 is after latest_ledger 10"},
		{"upgrade outside the range", `{"upgrades":[{"ledger":11,"protocol":23}]}`, "upgrades[0]: ledger 11 is outside 1..10"},
		{"upgrade at ledger zero", `{"upgrades":[{"ledger":0,"protocol":23}]}`, "upgrades[0]: ledger 0 is outside"},
		{"upgrades out of order", `{"upgrades":[{"ledger":6,"protocol":23},{"ledger":6,"protocol":24}]}`, "upgrades[1]: ledger 6 is not after"},
		{"undecodable past latest", `{"undecodable_from":11}`, "undecodable_from 11 is after latest_ledger 10"},
		{"unknown method", `{"faults":[{"method":"getEvents","calls":"1","status":500}]}`, `faults[0]: method "getEvents" is not one of`},
		{"calls empty", `{"faults":[{"method":"getLedgers","calls":"","status":500}]}`, `calls "" is not`},
		{"calls zero", `{"faults":[{"method":"getLedgers","calls":"0","status":500}]}`, `calls "0" is not`},
		{"calls reversed", `{"faults":[{"method":"getLedgers","calls":"3-2","status":500}]}`, `calls "3-2" is not`},
		{"calls not a number", `{"faults":[{"method":"getLedgers","calls":"1-x","status":500}]}`, `calls "1-x" is not`},
		{"delay not a duration", `{"faults":[{"method":"getLedgers","calls":"1","delay":"5"}]}`, `delay "5" is not a positive duration`},
		{"negative delay", `{"faults":[{"method":"getLedgers","calls":"1","delay":"-1s"}]}`, "not a positive duration"},
		{"status 200", `{"faults":[{"method":"getLedgers","calls":"1","status":200}]}`, "status 200 is not an HTTP error status"},
		{"status and rpc_error", `{"faults":[{"method":"getLedgers","calls":"1","status":500,"rpc_error":{"code":1,"message":"x"}}]}`, "exclusive"},
		{"retry_after without status", `{"faults":[{"method":"getLedgers","calls":"1","delay":"1s","retry_after":"1"}]}`, "retry_after needs a status"},
		{"retry_after not seconds", `{"faults":[{"method":"getLedgers","calls":"1","status":429,"retry_after":"soon"}]}`, `retry_after "soon" is not a number of seconds`},
		{"oldest_ledger on another method", `{"faults":[{"method":"getNetwork","calls":"1","oldest_ledger":5}]}`, "oldest_ledger applies to getLedgers"},
		{"fault that changes nothing", `{"faults":[{"method":"getLedgers","calls":"1"}]}`, "fault changes nothing"},
		{"activity without wasm", `{"activity":{"every":2,"contracts":4}}`, "activity needs every, contracts and wasm"},
		{"activity every zero", `{"activity":{"every":0,"contracts":4,"wasm":["AGFzbQEAAAA="]}}`, "activity needs every, contracts and wasm"},
		{"activity without contracts", `{"activity":{"every":2,"wasm":["AGFzbQEAAAA="]}}`, "activity needs every, contracts and wasm"},
		{"min_calls unknown method", `{"expect":{"min_calls":{"getEvents":1}}}`, `expect.min_calls: unknown method "getEvents"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := Parse([]byte(tt.json))
			if err == nil {
				t.Fatalf("Parse(%s) = %+v, want an error", tt.json, s)
			}
			if !errors.Is(err, errScenario) {
				t.Errorf("error = %v, want errors.Is errScenario", err)
			}
			if !strings.Contains(err.Error(), tt.wantIn) {
				t.Errorf("error = %q, want it to contain %q", err, tt.wantIn)
			}
		})
	}
}

// TestParse_ShippedScenarios loads every file in scripts/fakerpc/scenarios,
// so a broken scenario fails here with a clear message as well as in the
// end-to-end test.
func TestParse_ShippedScenarios(t *testing.T) {
	files, err := filepath.Glob("../../scripts/fakerpc/scenarios/*.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no scenario files found")
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			b, err := os.ReadFile(f) // #nosec G304 -- fixed test directory
			if err != nil {
				t.Fatal(err)
			}
			s, err := Parse(b)
			if err != nil {
				t.Fatal(err)
			}
			if s.Description == "" {
				t.Error("scenario has no description")
			}
		})
	}
}

func TestParse_Defaults(t *testing.T) {
	s, err := Parse([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	d := Default()
	if s.NetworkPassphrase != config.Testnet.Passphrase || s.OldestLedger != 1 || s.LatestLedger != 10 {
		t.Errorf("Parse({}) = %+v, want testnet ledgers 1..10", s)
	}
	if d.NetworkPassphrase != s.NetworkPassphrase || d.OldestLedger != s.OldestLedger || d.LatestLedger != s.LatestLedger || len(d.Faults) != 0 {
		t.Errorf("Default() = %+v, want the same node as Parse({})", d)
	}
}

// client returns an RPC client for srv that never retries, so each test
// call is exactly one request and the fault arithmetic is visible.
func client(t *testing.T, url string) *rpc.Client {
	t.Helper()
	c, err := rpc.New(rpc.Config{URL: url, MaxAttempts: 1, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func serve(t *testing.T, scenario string) (*Server, *rpc.Client, string) {
	t.Helper()
	s, err := Parse([]byte(scenario))
	if err != nil {
		t.Fatal(err)
	}
	fake := New(s)
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	return fake, client(t, srv.URL), srv.URL
}

func TestServer_FaultsApplyToTheirCalls(t *testing.T) {
	fake, c, _ := serve(t, `{"faults":[
		{"method":"getLatestLedger","calls":"2-3","status":503},
		{"method":"getLatestLedger","calls":"5-","rpc_error":{"code":-32603,"message":"boom"}}
	]}`)
	ctx := context.Background()

	tests := []struct {
		call    int
		wantErr string // "" means a normal answer
	}{
		{1, ""},
		{2, "status 503"},
		{3, "status 503"},
		{4, ""},
		{5, "rpc error -32603: boom"},
		{6, "rpc error -32603: boom"},
	}
	for _, tt := range tests {
		l, err := c.GetLatestLedger(ctx)
		if tt.wantErr == "" {
			if err != nil || l.Sequence != 10 {
				t.Errorf("call %d = %+v, %v; want ledger 10", tt.call, l, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
			t.Errorf("call %d error = %v, want %q", tt.call, err, tt.wantErr)
		}
	}
	if got := fake.Calls("getLatestLedger"); got != 6 {
		t.Errorf("Calls(getLatestLedger) = %d, want 6", got)
	}
	// Counters are per method.
	if _, err := c.GetNetwork(ctx); err != nil {
		t.Fatal(err)
	}
	if got := fake.Calls("getNetwork"); got != 1 {
		t.Errorf("Calls(getNetwork) = %d, want 1", got)
	}
}

func TestServer_StatusCarriesRetryAfter(t *testing.T) {
	_, _, url := serve(t, `{"faults":[{"method":"getNetwork","calls":"1","status":429,"retry_after":"7"}]}`)
	resp := post(t, url, `{"jsonrpc":"2.0","id":1,"method":"getNetwork"}`)
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") != "7" {
		t.Errorf("status %d Retry-After %q, want 429 and 7", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
}

func TestServer_DelayTimesOutTheClientAndEndsEarly(t *testing.T) {
	_, _, url := serve(t, `{"faults":[{"method":"getNetwork","calls":"1","delay":"10s"}]}`)
	c, err := rpc.New(rpc.Config{URL: url, MaxAttempts: 1, Timeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = c.GetNetwork(context.Background())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want a per-attempt timeout", err)
	}
	// The second call is not delayed, and the server is not still busy
	// sleeping out the first.
	if _, err := c.GetNetwork(context.Background()); err != nil {
		t.Fatalf("second call: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("took %s; the delayed handler should end when the client gives up", elapsed)
	}
}

func TestServer_RetentionWindow(t *testing.T) {
	_, c, _ := serve(t, `{"latest_ledger":450,"faults":[{"method":"getLedgers","calls":"3-","oldest_ledger":300}]}`)
	ctx := context.Background()

	first, err := c.GetLedgers(ctx, rpc.LedgersRequest{StartLedger: 1, Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	if first.OldestLedger != 1 || len(first.Ledgers) != 200 || first.Ledgers[199].Sequence != 200 {
		t.Errorf("first page oldest %d with %d ledgers, want oldest 1 and ledgers 1..200", first.OldestLedger, len(first.Ledgers))
	}
	tail, err := c.GetLedgers(ctx, rpc.LedgersRequest{StartLedger: 440, Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	if len(tail.Ledgers) != 11 {
		t.Errorf("page from 440 has %d ledgers, want 11 (stops at latest)", len(tail.Ledgers))
	}
	// From the third call the node has pruned below 300.
	probe, err := c.GetLedgers(ctx, rpc.LedgersRequest{StartLedger: 450, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if probe.OldestLedger != 300 {
		t.Errorf("oldest = %d after pruning, want 300", probe.OldestLedger)
	}
	_, err = c.GetLedgers(ctx, rpc.LedgersRequest{StartLedger: 201, Limit: 200})
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != -32600 || !strings.Contains(rpcErr.Message, "oldest ledger: 300") {
		t.Errorf("start below the pruned window: %v, want stellar-rpc's -32600", err)
	}
}

func TestServer_LedgerMetadata(t *testing.T) {
	_, c, _ := serve(t, `{"latest_ledger":8,"protocol":22,"upgrades":[{"ledger":4,"protocol":23},{"ledger":6,"protocol":24}],"undecodable_from":8}`)
	page, err := c.GetLedgers(context.Background(), rpc.LedgersRequest{StartLedger: 1, Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	wantProtocol := []uint32{22, 22, 22, 23, 23, 24, 24}
	for i, want := range wantProtocol {
		var m xdr.LedgerCloseMeta
		if err := xdr.SafeUnmarshalBase64(page.Ledgers[i].MetadataXDR, &m); err != nil {
			t.Fatalf("ledger %d: %v", i+1, err)
		}
		if seq := m.LedgerSequence(); seq != uint32(i+1) {
			t.Errorf("ledger %d metadata is for %d", i+1, seq)
		}
		if got := m.ProtocolVersion(); got != want {
			t.Errorf("ledger %d protocol = %d, want %d", i+1, got, want)
		}
	}
	undecodable := page.Ledgers[7]
	var m xdr.LedgerCloseMeta
	if err := xdr.SafeUnmarshalBase64(undecodable.MetadataXDR, &m); err == nil {
		t.Error("ledger 8 metadata decoded; want an arm no SDK knows")
	}
	var h xdr.LedgerHeaderHistoryEntry
	if err := xdr.SafeUnmarshalBase64(undecodable.HeaderXDR, &h); err != nil || h.Header.LedgerVersion != 24 || h.Header.LedgerSeq != 8 {
		t.Errorf("ledger 8 header = %+v, %v; want ledger 8 at protocol 24", h.Header, err)
	}
}

// TestServer_ActivityChanges decodes the served ledgers with ingest, as sync
// does, and checks each round against the schedule Activity documents:
// uploads and the reference first, creations in generation 0, updates
// after, an upgrade of every Wasm contract per generation, and nothing in
// the ledgers between rounds.
func TestServer_ActivityChanges(t *testing.T) {
	mod := func(b byte) []byte { return []byte{0, 'a', 's', 'm', 1, 0, 0, 0, 0, 2, 'x', b} }
	wasm := [][]byte{mod(1), mod(2)}
	sc, err := json.Marshal(map[string]any{"latest_ledger": 24, "activity": map[string]any{"every": 3, "contracts": 4, "wasm": wasm}})
	if err != nil {
		t.Fatal(err)
	}
	_, c, _ := serve(t, string(sc))
	page, err := c.GetLedgers(context.Background(), rpc.LedgersRequest{StartLedger: 1, Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	hashOf := func(i int) string { h := sha256.Sum256(wasm[i%2]); return hex.EncodeToString(h[:]) }
	var got []string
	for _, l := range page.Ledgers {
		var m xdr.LedgerCloseMeta
		if err := xdr.SafeUnmarshalBase64(l.MetadataXDR, &m); err != nil {
			t.Fatalf("ledger %d: %v", l.Sequence, err)
		}
		changes, err := ingest.Changes(m)
		if err != nil {
			t.Fatalf("ledger %d: %v", l.Sequence, err)
		}
		if len(changes) > 0 && l.Sequence%3 != 0 {
			t.Errorf("ledger %d has %d changes; rounds are every 3rd ledger", l.Sequence, len(changes))
		}
		for _, ch := range changes {
			d := ch.Entry.Data
			kind := map[ingest.ChangeKind]string{ingest.Created: "created", ingest.Updated: "updated"}[ch.Kind]
			switch {
			case d.ContractCode != nil:
				got = append(got, fmt.Sprintf("%d %s code %s", l.Sequence, kind, hex.EncodeToString(d.ContractCode.Hash[:])))
			case ingest.IsExecRefKey(*d.ContractData):
				ref, err := ingest.DecodeExecRef(*d.ContractData)
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, fmt.Sprintf("%d %s ref %s", l.Sequence, kind, ref.WasmHash))
			default:
				in, err := ingest.DecodeInstance(*d.ContractData)
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, fmt.Sprintf("%d %s %s %s %s", l.Sequence, kind, in.Kind, in.WasmHash, in.SACAsset))
			}
		}
	}
	h0, h1 := hashOf(0), hashOf(1)
	want := []string{
		"3 created code " + h0, "3 created code " + h1, "3 created ref " + h0, "3 created wasm " + h0 + " ",
		"6 created wasm " + h1 + " ",
		"9 created wasm_ref  ",
		"12 created sac  FAKE3:GFAKE",
		"15 updated ref " + h1, "15 updated wasm " + h1 + " ",
		"18 updated wasm " + h0 + " ",
		"21 updated wasm_ref  ",
		"24 updated sac  FAKE3:GFAKE",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("changes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestServer_NetworkAndLatestReportProtocol(t *testing.T) {
	_, c, _ := serve(t, `{"network_passphrase":"Public Global Stellar Network ; September 2015","protocol":22,"upgrades":[{"ledger":10,"protocol":23}]}`)
	n, err := c.GetNetwork(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n.Passphrase != config.Mainnet.Passphrase || n.ProtocolVersion != 23 {
		t.Errorf("getNetwork = %+v, want mainnet at protocol 23", n)
	}
	l, err := c.GetLatestLedger(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if l.ProtocolVersion != 23 {
		t.Errorf("getLatestLedger protocol = %d, want 23", l.ProtocolVersion)
	}
}

func TestServer_RejectsWhatItDoesNotServe(t *testing.T) {
	_, _, url := serve(t, `{}`)
	tests := []struct {
		name, body string
		wantStatus int
		wantIn     string
	}{
		{"not JSON", `{`, http.StatusBadRequest, "bad request"},
		{"unknown method", `{"jsonrpc":"2.0","id":1,"method":"getEvents"}`, http.StatusOK, `"code":-32601`},
		{"start past latest", `{"jsonrpc":"2.0","id":1,"method":"getLedgers","params":{"startLedger":11}}`, http.StatusOK, `"code":-32600`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp := post(t, url, tt.body)
			defer func() { _ = resp.Body.Close() }()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != tt.wantStatus || !strings.Contains(string(body), tt.wantIn) {
				t.Errorf("status %d body %s, want %d containing %s", resp.StatusCode, body, tt.wantStatus, tt.wantIn)
			}
		})
	}
}

func TestServer_EchoesRequestID(t *testing.T) {
	_, _, url := serve(t, `{}`)
	resp := post(t, url, `{"jsonrpc":"2.0","id":"abc","method":"getNetwork"}`)
	defer func() { _ = resp.Body.Close() }()
	var body struct {
		ID json.RawMessage `json:"id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if string(body.ID) != `"abc"` {
		t.Errorf("id = %s, want \"abc\"", body.ID)
	}
}

func post(t *testing.T, url, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader([]byte(body)))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}
