// Package fakerpc is a scriptable Stellar RPC fake. It serves getNetwork,
// getLatestLedger and getLedgers for a synthetic range of ledgers, and a
// Scenario scripts failures by method and call count: HTTP 429 with
// Retry-After, bursts of 5xx, responses slower than the client's timeout,
// JSON-RPC errors, a retention window that moves, a protocol upgrade,
// ledger metadata this build cannot decode, and a node on another network.
// With Activity set, ledgers also carry contract changes: Wasm uploads,
// contract creations and upgrades, Stellar Asset Contracts and CAP-85
// executable references, so a sync run writes every index table.
//
// Most of the sync loop's resilience code is tested with in-process fakes.
// This one is served over real HTTP, so a test that points the sync
// command at it exercises the RPC client, its retries and the CLI's exit
// codes together. scripts/fakerpc serves a scenario file standalone, and
// cmd/sep47idx runs sync against every scenario in scripts/fakerpc/scenarios.
// The format is documented in scripts/fakerpc/README.md.
package fakerpc

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/rpc"
	"github.com/stellar/go-stellar-sdk/xdr"
)

// Methods lists the JSON-RPC methods the fake serves. A fault naming any
// other method is rejected when the scenario is parsed, since it could
// never fire.
var Methods = []string{"getNetwork", "getLatestLedger", "getLedgers"}

// errScenario means a scenario file is malformed or inconsistent.
var errScenario = errors.New("invalid fakerpc scenario")

// Scenario is one scripted RPC node. The zero value of every optional
// field reproduces the original scripts/fakerpc: testnet, ledgers 1..10,
// no faults.
type Scenario struct {
	// Description says what the scenario reproduces, in a sentence.
	Description string `json:"description"`
	// NetworkPassphrase is what getNetwork reports. Empty means testnet.
	NetworkPassphrase string `json:"network_passphrase,omitempty"`
	// OldestLedger and LatestLedger bound the retained ledgers. Zero
	// means 1 and 10.
	OldestLedger uint32 `json:"oldest_ledger,omitempty"`
	LatestLedger uint32 `json:"latest_ledger,omitempty"`
	// Protocol is the ledgerVersion in every ledger header until the
	// first upgrade. Zero leaves it unset, as the original fake did, and
	// sync then records no protocol.
	Protocol uint32 `json:"protocol,omitempty"`
	// Upgrades change the protocol from a ledger onward, in ledger order.
	Upgrades []Upgrade `json:"upgrades,omitempty"`
	// UndecodableFrom, if set, makes the metadata of this ledger and every
	// later one a LedgerCloseMeta arm no SDK knows, while the header still
	// names the protocol: what a protocol upgrade the pinned SDK cannot
	// decode looks like on the wire.
	UndecodableFrom uint32 `json:"undecodable_from,omitempty"`
	// Activity, if set, puts contract changes in the ledgers' metadata.
	Activity *Activity `json:"activity,omitempty"`
	// Faults script failures; the first fault matching a call applies.
	Faults []Fault `json:"faults,omitempty"`
	// SyncArgs are the sync flags the scenario is meant to be run with,
	// after --network testnet --db <file> --rpc-url <fake>. The fake
	// itself ignores them.
	SyncArgs []string `json:"sync_args,omitempty"`
	// Expect is the outcome the end-to-end tests assert. The fake itself
	// ignores it.
	Expect Expect `json:"expect"`
}

// Activity scripts contract changes, deterministically by ledger, so two
// runs against the same scenario see the same chain. Every Every-th ledger
// holds one round. Round k (counting from 1) touches contract
// (k-1) mod Contracts, in generation (k-1) div Contracts: generation 0
// creates it and each later one updates it. By contract number c:
//
//   - c mod 4 = 3 is a Stellar Asset Contract, never upgraded;
//   - c mod 4 = 2 runs the executable reference (contract 0, tag "fake");
//   - any other c runs Wasm[(c+generation) mod len(Wasm)], so with more
//     than one module every generation is an upgrade.
//
// Round 1 first uploads every module (CONTRACT_CODE created) and creates
// the reference entry, pointing at Wasm[0]; each later round that touches
// contract 0 points it at Wasm[generation mod len(Wasm)], which upgrades
// every contract that references it. The changes ride in the ledger's
// upgrade metadata, which ingest reads like transaction metadata: the fake
// has no transactions to put them in.
type Activity struct {
	Every     uint32   `json:"every"`
	Contracts uint32   `json:"contracts"`
	Wasm      [][]byte `json:"wasm"` // base64 in JSON
}

// activityTag is the executable reference tag contract 0 owns.
const activityTag = "fake"

// Upgrade switches the protocol at a ledger.
type Upgrade struct {
	Ledger   uint32 `json:"ledger"`
	Protocol uint32 `json:"protocol"`
}

// Fault replaces or alters the response to some calls of one method.
type Fault struct {
	// Method is one of Methods.
	Method string `json:"method"`
	// Calls selects calls of Method by their 1-based count: "3" is the
	// third call, "2-4" the second to fourth, "5-" the fifth onward.
	// Each method is counted separately, retries included.
	Calls string `json:"calls"`
	// Delay holds the response back, as a Go duration ("2s"). Longer
	// than the client's --rpc-timeout, it is a timeout; the wait ends
	// early if the client gives up.
	Delay string `json:"delay,omitempty"`
	// Status, if set, answers with this HTTP status instead of a result.
	Status int `json:"status,omitempty"`
	// RetryAfter is the Retry-After header sent with Status, in seconds.
	RetryAfter string `json:"retry_after,omitempty"`
	// RPCError, if set, answers HTTP 200 with this JSON-RPC error object.
	RPCError *rpc.Error `json:"rpc_error,omitempty"`
	// OldestLedger, if set, is the oldest retained ledger for the
	// matched calls: the node pruning history while sync runs. getLedgers
	// then reports it, and refuses a start below it as a real node does.
	OldestLedger uint32 `json:"oldest_ledger,omitempty"`

	from, to int // parsed Calls; to == 0 means no upper bound
	delay    time.Duration
}

// Expect is what a sync run against the scenario must produce.
type Expect struct {
	// Exit is the sync command's exit status.
	Exit int `json:"exit"`
	// ErrorCode is the "code" of sync's --json error, when Exit is not 0.
	ErrorCode string `json:"error_code,omitempty"`
	// ErrorContains is a fragment of that error's message.
	ErrorContains string `json:"error_contains,omitempty"`
	// NoDatabase means sync must stop before creating the database.
	NoDatabase bool `json:"no_database,omitempty"`
	// LastLedger is the stored last_ledger; nil means it must be unset.
	LastLedger *uint32 `json:"last_ledger"`
	// LastProtocol is the stored last_protocol; nil means it must be unset.
	LastProtocol *uint32 `json:"last_protocol"`
	// MinCalls is the least number of calls each method must have
	// received, which shows that a failure was retried rather than
	// answered from somewhere else.
	MinCalls map[string]int `json:"min_calls,omitempty"`
	// LogContains are fragments sync's log (stderr) must contain.
	LogContains []string `json:"log_contains,omitempty"`
}

// Parse decodes and validates a scenario. Unknown fields are rejected so
// a misspelled fault cannot silently not fire.
func Parse(b []byte) (*Scenario, error) {
	var s Scenario
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("%w: %w", errScenario, err)
	}
	if dec.More() {
		return nil, fmt.Errorf("%w: trailing data", errScenario)
	}
	if err := s.normalize(); err != nil {
		return nil, fmt.Errorf("%w: %w", errScenario, err)
	}
	return &s, nil
}

// Default is the scenario scripts/fakerpc serves without -scenario: the
// original fake's testnet ledgers 1..10 and no faults.
func Default() *Scenario {
	return &Scenario{
		Description:       "testnet ledgers 1..10, no faults",
		NetworkPassphrase: config.Testnet.Passphrase,
		OldestLedger:      1,
		LatestLedger:      10,
	}
}

func (s *Scenario) normalize() error {
	if s.NetworkPassphrase == "" {
		s.NetworkPassphrase = config.Testnet.Passphrase
	}
	if s.OldestLedger == 0 {
		s.OldestLedger = 1
	}
	if s.LatestLedger == 0 {
		s.LatestLedger = 10
	}
	if s.OldestLedger > s.LatestLedger {
		return fmt.Errorf("oldest_ledger %d is after latest_ledger %d", s.OldestLedger, s.LatestLedger)
	}
	for i, u := range s.Upgrades {
		if u.Ledger < 1 || u.Ledger > s.LatestLedger {
			return fmt.Errorf("upgrades[%d]: ledger %d is outside 1..%d", i, u.Ledger, s.LatestLedger)
		}
		if i > 0 && u.Ledger <= s.Upgrades[i-1].Ledger {
			return fmt.Errorf("upgrades[%d]: ledger %d is not after the previous upgrade", i, u.Ledger)
		}
	}
	if s.UndecodableFrom > s.LatestLedger {
		return fmt.Errorf("undecodable_from %d is after latest_ledger %d", s.UndecodableFrom, s.LatestLedger)
	}
	if a := s.Activity; a != nil {
		if a.Every == 0 || a.Contracts == 0 || len(a.Wasm) == 0 {
			return errors.New("activity needs every, contracts and wasm")
		}
	}
	for i := range s.Faults {
		if err := s.Faults[i].normalize(); err != nil {
			return fmt.Errorf("faults[%d]: %w", i, err)
		}
	}
	for m := range s.Expect.MinCalls {
		if !slices.Contains(Methods, m) {
			return fmt.Errorf("expect.min_calls: unknown method %q", m)
		}
	}
	return nil
}

func (f *Fault) normalize() error {
	if !slices.Contains(Methods, f.Method) {
		return fmt.Errorf("method %q is not one of %s", f.Method, strings.Join(Methods, ", "))
	}
	from, to, err := parseCalls(f.Calls)
	if err != nil {
		return err
	}
	f.from, f.to = from, to
	if f.Delay != "" {
		d, err := time.ParseDuration(f.Delay)
		if err != nil || d <= 0 {
			return fmt.Errorf("delay %q is not a positive duration", f.Delay)
		}
		f.delay = d
	}
	if f.Status != 0 && (f.Status < 300 || f.Status > 599) {
		return fmt.Errorf("status %d is not an HTTP error status (300..599)", f.Status)
	}
	if f.Status != 0 && f.RPCError != nil {
		return errors.New("status and rpc_error are exclusive: a response is one or the other")
	}
	if f.RetryAfter != "" {
		if f.Status == 0 {
			return errors.New("retry_after needs a status")
		}
		if n, err := strconv.Atoi(f.RetryAfter); err != nil || n < 0 {
			return fmt.Errorf("retry_after %q is not a number of seconds", f.RetryAfter)
		}
	}
	if f.OldestLedger != 0 && f.Method != "getLedgers" {
		return errors.New("oldest_ledger applies to getLedgers, which is where the retention window is reported")
	}
	if f.delay == 0 && f.Status == 0 && f.RPCError == nil && f.OldestLedger == 0 {
		return errors.New("fault changes nothing: set delay, status, rpc_error or oldest_ledger")
	}
	return nil
}

func parseCalls(s string) (from, to int, err error) {
	bad := fmt.Errorf("calls %q is not N, N-M or N- with 1 <= N <= M", s)
	lo, hi, isRange := strings.Cut(s, "-")
	from, err = strconv.Atoi(lo)
	if err != nil || from < 1 {
		return 0, 0, bad
	}
	if !isRange {
		return from, from, nil
	}
	if hi == "" {
		return from, 0, nil
	}
	to, err = strconv.Atoi(hi)
	if err != nil || to < from {
		return 0, 0, bad
	}
	return from, to, nil
}

func (f *Fault) matches(method string, call int) bool {
	return f.Method == method && call >= f.from && (f.to == 0 || call <= f.to)
}

// Server serves a Scenario. It is safe for concurrent use.
type Server struct {
	s     *Scenario
	mu    sync.Mutex
	calls map[string]int
}

// New returns a Server for s, which must come from Parse or Default.
func New(s *Scenario) *Server {
	return &Server{s: s, calls: map[string]int{}}
}

// Calls returns how many requests for method the server has received.
func (srv *Server) Calls(method string) int {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	return srv.calls[method]
}

func (srv *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			StartLedger uint32 `json:"startLedger"`
			Pagination  *struct {
				Limit uint32 `json:"limit"`
			} `json:"pagination"`
		} `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}

	srv.mu.Lock()
	srv.calls[req.Method]++
	call := srv.calls[req.Method]
	srv.mu.Unlock()

	var fault *Fault
	for i := range srv.s.Faults {
		if srv.s.Faults[i].matches(req.Method, call) {
			fault = &srv.s.Faults[i]
			break
		}
	}
	oldest := srv.s.OldestLedger
	if fault != nil {
		if fault.delay > 0 {
			t := time.NewTimer(fault.delay)
			select {
			case <-r.Context().Done():
				t.Stop()
				return // the client timed out; nobody reads a response
			case <-t.C:
			}
		}
		if fault.Status != 0 {
			if fault.RetryAfter != "" {
				w.Header().Set("Retry-After", fault.RetryAfter)
			}
			http.Error(w, fmt.Sprintf("fakerpc: scripted %d on %s call %d", fault.Status, req.Method, call), fault.Status)
			return
		}
		if fault.RPCError != nil {
			writeJSON(w, req.ID, nil, fault.RPCError)
			return
		}
		if fault.OldestLedger != 0 {
			oldest = fault.OldestLedger
		}
	}

	switch req.Method {
	case "getNetwork":
		writeJSON(w, req.ID, rpc.Network{Passphrase: srv.s.NetworkPassphrase, ProtocolVersion: srv.s.protocolAt(srv.s.LatestLedger)}, nil)
	case "getLatestLedger":
		writeJSON(w, req.ID, rpc.LatestLedger{Sequence: srv.s.LatestLedger, ProtocolVersion: srv.s.protocolAt(srv.s.LatestLedger)}, nil)
	case "getLedgers":
		start := req.Params.StartLedger
		if start < oldest || start > srv.s.LatestLedger {
			// What stellar-rpc answers for a start outside retention.
			writeJSON(w, req.ID, nil, &rpc.Error{Code: -32600, Message: fmt.Sprintf(
				"start ledger must be between the oldest ledger: %d and the latest ledger: %d for this rpc instance", oldest, srv.s.LatestLedger)})
			return
		}
		limit := uint32(rpc.MaxLedgersLimit)
		if p := req.Params.Pagination; p != nil && p.Limit > 0 && p.Limit < limit {
			limit = p.Limit
		}
		page := rpc.LedgersPage{OldestLedger: oldest, LatestLedger: srv.s.LatestLedger}
		for seq := start; seq <= srv.s.LatestLedger && len(page.Ledgers) < int(limit); seq++ {
			l, err := srv.s.ledger(seq)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			page.Ledgers = append(page.Ledgers, l)
		}
		writeJSON(w, req.ID, page, nil)
	default:
		writeJSON(w, req.ID, nil, &rpc.Error{Code: -32601, Message: "method not found"})
	}
}

func (s *Scenario) protocolAt(seq uint32) uint32 {
	p := s.Protocol
	for _, u := range s.Upgrades {
		if seq >= u.Ledger {
			p = u.Protocol
		}
	}
	return p
}

// ledger builds one getLedgers entry. Metadata is a minimal v0
// LedgerCloseMeta: a header with the sequence and protocol and no
// transactions, which is all sync needs to advance.
func (s *Scenario) ledger(seq uint32) (rpc.Ledger, error) {
	header := xdr.LedgerHeaderHistoryEntry{Header: xdr.LedgerHeader{
		LedgerSeq:     xdr.Uint32(seq),
		LedgerVersion: xdr.Uint32(s.protocolAt(seq)),
	}}
	if s.UndecodableFrom != 0 && seq >= s.UndecodableFrom {
		headerXDR, err := xdr.MarshalBase64(header)
		if err != nil {
			return rpc.Ledger{}, fmt.Errorf("marshal header %d: %w", seq, err)
		}
		// A LedgerCloseMeta union arm (99) that no SDK version defines.
		unknownArm := []byte{0, 0, 0, 99}
		return rpc.Ledger{Sequence: seq, HeaderXDR: headerXDR, MetadataXDR: base64.StdEncoding.EncodeToString(unknownArm)}, nil
	}
	v0 := xdr.LedgerCloseMetaV0{LedgerHeader: header}
	if changes := s.activityChanges(seq); len(changes) > 0 {
		// The upgrade itself is a no-op base-reserve change; ingest reads
		// only the entry changes that follow it.
		reserve := xdr.Uint32(5_000_000)
		v0.UpgradesProcessing = []xdr.UpgradeEntryMeta{{
			Upgrade: xdr.LedgerUpgrade{Type: xdr.LedgerUpgradeTypeLedgerUpgradeBaseReserve, NewBaseReserve: &reserve},
			Changes: changes,
		}}
	}
	meta, err := xdr.MarshalBase64(xdr.LedgerCloseMeta{V: 0, V0: &v0})
	if err != nil {
		return rpc.Ledger{}, fmt.Errorf("marshal meta %d: %w", seq, err)
	}
	return rpc.Ledger{Sequence: seq, MetadataXDR: meta}, nil
}

// activityChanges returns the Activity round in ledger seq, in apply order,
// or nil when seq holds none.
func (s *Scenario) activityChanges(seq uint32) xdr.LedgerEntryChanges {
	a := s.Activity
	if a == nil || seq%a.Every != 0 {
		return nil
	}
	k := seq / a.Every
	c, gen := (k-1)%a.Contracts, (k-1)/a.Contracts
	hashOf := func(i uint32) xdr.Hash { return xdr.Hash(sha256.Sum256(a.Wasm[int(i)%len(a.Wasm)])) }
	entry := func(d xdr.LedgerEntryData) *xdr.LedgerEntry {
		return &xdr.LedgerEntry{LastModifiedLedgerSeq: xdr.Uint32(seq), Data: d}
	}
	change := func(created bool, d xdr.LedgerEntryData) xdr.LedgerEntryChange {
		if created {
			return xdr.LedgerEntryChange{Type: xdr.LedgerEntryChangeTypeLedgerEntryCreated, Created: entry(d)}
		}
		return xdr.LedgerEntryChange{Type: xdr.LedgerEntryChangeTypeLedgerEntryUpdated, Updated: entry(d)}
	}
	var out xdr.LedgerEntryChanges
	if k == 1 {
		for _, code := range a.Wasm {
			out = append(out, change(true, xdr.LedgerEntryData{Type: xdr.LedgerEntryTypeContractCode,
				ContractCode: &xdr.ContractCodeEntry{Hash: xdr.Hash(sha256.Sum256(code)), Code: code}}))
		}
	}
	if c == 0 {
		h := hashOf(gen)
		b := xdr.ScBytes(h[:])
		tag := xdr.ScString(activityTag)
		out = append(out, change(k == 1, xdr.LedgerEntryData{Type: xdr.LedgerEntryTypeContractData, ContractData: &xdr.ContractDataEntry{
			Contract: activityAddress(0), Durability: xdr.ContractDataDurabilityPersistent,
			Key: xdr.ScVal{Type: xdr.ScValTypeScvExecutableTag, ExecutableTag: &tag},
			Val: xdr.ScVal{Type: xdr.ScValTypeScvBytes, Bytes: &b},
		}}))
	}
	var inst xdr.ScContractInstance
	switch c % 4 {
	case 3:
		inst.Executable = xdr.ContractExecutable{Type: xdr.ContractExecutableTypeContractExecutableStellarAsset}
		name := xdr.ScString(fmt.Sprintf("FAKE%d:GFAKE", c))
		meta := &xdr.ScMap{{Key: activitySym("name"), Val: xdr.ScVal{Type: xdr.ScValTypeScvString, Str: &name}}}
		storage := xdr.ScMap{{Key: activitySym("METADATA"), Val: xdr.ScVal{Type: xdr.ScValTypeScvMap, Map: &meta}}}
		inst.Storage = &storage
	case 2:
		inst.Executable = xdr.ContractExecutable{Type: xdr.ContractExecutableTypeContractExecutableExternalRef,
			ExternalRef: &xdr.ContractExecutableExternalRef{ExecutableOwner: activityAddress(0), Tag: xdr.ScString(activityTag)}}
	default:
		h := hashOf(c + gen)
		inst.Executable = xdr.ContractExecutable{Type: xdr.ContractExecutableTypeContractExecutableWasm, WasmHash: &h}
	}
	out = append(out, change(gen == 0, xdr.LedgerEntryData{Type: xdr.LedgerEntryTypeContractData, ContractData: &xdr.ContractDataEntry{
		Contract: activityAddress(c), Durability: xdr.ContractDataDurabilityPersistent,
		Key: xdr.ScVal{Type: xdr.ScValTypeScvLedgerKeyContractInstance},
		Val: xdr.ScVal{Type: xdr.ScValTypeScvContractInstance, Instance: &inst},
	}}))
	return out
}

// activityAddress is the address of Activity contract c.
func activityAddress(c uint32) xdr.ScAddress {
	id := xdr.ContractId(sha256.Sum256([]byte(fmt.Sprintf("fakerpc activity contract %d", c))))
	return xdr.ScAddress{Type: xdr.ScAddressTypeScAddressTypeContract, ContractId: &id}
}

func activitySym(s string) xdr.ScVal {
	sym := xdr.ScSymbol(s)
	return xdr.ScVal{Type: xdr.ScValTypeScvSymbol, Sym: &sym}
}

func writeJSON(w http.ResponseWriter, id json.RawMessage, result any, rpcErr *rpc.Error) {
	w.Header().Set("Content-Type", "application/json")
	body := struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  any             `json:"result,omitempty"`
		Error   *rpc.Error      `json:"error,omitempty"`
	}{JSONRPC: "2.0", ID: id, Result: result, Error: rpcErr}
	// A failed write means the client went away; there is no one to tell.
	_ = json.NewEncoder(w).Encode(body)
}
