// Command tutorialrpc serves a small, fixed testnet-like network for the
// offline steps of docs/tutorial_sep41.md, so every output in that part of the
// tutorial can be reproduced without the network and checked in CI
// (scripts/check-tutorial.sh).
//
// The network holds one contract per golden fixture in testdata/wasm plus a
// native Stellar Asset Contract, at ledger 10. Contract IDs are derived from
// the fixture names, so they never change:
//
//	tutorialrpc -wasm testdata/wasm -print-seed   # the seed CSV, then exit
//	tutorialrpc -wasm testdata/wasm -addr 127.0.0.1:8545
//
// It answers getNetwork (the testnet passphrase), getLatestLedger, getLedgers
// (empty ledgers 1..10) and getLedgerEntries for the instance and code keys
// of its contracts. A key it does not hold is absent from the result, as on a
// real RPC. Nothing here is a real testnet contract.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/rpc"
	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/xdr"
)

const (
	oldestLedger uint32 = 1
	latestLedger uint32 = 10
	// liveUntil keeps every entry live well past the network's latest ledger.
	liveUntil uint32 = 3_000_000
	maxBody          = 1 << 20
)

// fixtures are the contracts of the tutorial network, in seed order. An empty
// file is the native Stellar Asset Contract.
var fixtures = []struct{ name, file string }{
	{"token-full-sep", "token_full_sep.wasm"},
	{"token-full-legacy", "token_full_legacy.wasm"},
	{"token-full-legacy-2", "token_full_legacy.wasm"},
	{"token-partial", "token_partial.wasm"},
	{"not-token", "not_token.wasm"},
	{"multi-sep", "multi_sep.wasm"},
	{"native-sac", ""},
}

type contract struct {
	name, id string
	raw      xdr.ContractId
	wasmHash *xdr.Hash
}

type world struct {
	contracts []contract
	instances map[string]string // base64 LedgerKey -> base64 LedgerEntryData
	codes     map[string]string // base64 LedgerKey -> base64 LedgerEntryData
}

func contractIDFor(name string) xdr.ContractId {
	return xdr.ContractId(sha256.Sum256([]byte("soroindex tutorial contract " + name)))
}

func loadWorld(dir string) (*world, error) {
	w := &world{instances: map[string]string{}, codes: map[string]string{}}
	for _, f := range fixtures {
		raw := contractIDFor(f.name)
		id, err := strkey.Encode(strkey.VersionByteContract, raw[:])
		if err != nil {
			return nil, err
		}
		c := contract{name: f.name, id: id, raw: raw}
		inst := xdr.ScContractInstance{Executable: xdr.ContractExecutable{Type: xdr.ContractExecutableTypeContractExecutableStellarAsset}}
		if f.file == "" {
			name := xdr.ScString("native")
			meta := xdr.ScMap{{Key: sym("name"), Val: xdr.ScVal{Type: xdr.ScValTypeScvString, Str: &name}}}
			metaPtr := &meta
			storage := xdr.ScMap{{Key: sym("METADATA"), Val: xdr.ScVal{Type: xdr.ScValTypeScvMap, Map: &metaPtr}}}
			inst.Storage = &storage
		} else {
			code, err := os.ReadFile(filepath.Join(dir, f.file)) // #nosec G304 -- fixture directory chosen by the operator
			if err != nil {
				return nil, err
			}
			hash := xdr.Hash(sha256.Sum256(code))
			c.wasmHash = &hash
			inst.Executable = xdr.ContractExecutable{Type: xdr.ContractExecutableTypeContractExecutableWasm, WasmHash: &hash}
			key, data, err := codeEntry(hash, code)
			if err != nil {
				return nil, err
			}
			w.codes[key] = data
		}
		key, data, err := instanceEntry(raw, inst)
		if err != nil {
			return nil, err
		}
		w.instances[key] = data
		w.contracts = append(w.contracts, c)
	}
	return w, nil
}

func sym(s string) xdr.ScVal {
	v := xdr.ScSymbol(s)
	return xdr.ScVal{Type: xdr.ScValTypeScvSymbol, Sym: &v}
}

func instanceEntry(raw xdr.ContractId, inst xdr.ScContractInstance) (string, string, error) {
	addr := xdr.ScAddress{Type: xdr.ScAddressTypeScAddressTypeContract, ContractId: &raw}
	keyVal := xdr.ScVal{Type: xdr.ScValTypeScvLedgerKeyContractInstance}
	key := xdr.LedgerKey{Type: xdr.LedgerEntryTypeContractData, ContractData: &xdr.LedgerKeyContractData{
		Contract: addr, Key: keyVal, Durability: xdr.ContractDataDurabilityPersistent}}
	data := xdr.LedgerEntryData{Type: xdr.LedgerEntryTypeContractData, ContractData: &xdr.ContractDataEntry{
		Contract: addr, Key: keyVal, Durability: xdr.ContractDataDurabilityPersistent,
		Val: xdr.ScVal{Type: xdr.ScValTypeScvContractInstance, Instance: &inst}}}
	return encodePair(key, data)
}

func codeEntry(hash xdr.Hash, code []byte) (string, string, error) {
	key := xdr.LedgerKey{Type: xdr.LedgerEntryTypeContractCode, ContractCode: &xdr.LedgerKeyContractCode{Hash: hash}}
	data := xdr.LedgerEntryData{Type: xdr.LedgerEntryTypeContractCode, ContractCode: &xdr.ContractCodeEntry{Hash: hash, Code: code}}
	return encodePair(key, data)
}

func encodePair(key xdr.LedgerKey, data xdr.LedgerEntryData) (string, string, error) {
	k, err := xdr.MarshalBase64(key)
	if err != nil {
		return "", "", err
	}
	d, err := xdr.MarshalBase64(data)
	return k, d, err
}

func ledgerMeta(seq uint32) (string, error) {
	return xdr.MarshalBase64(xdr.LedgerCloseMeta{V: 0, V0: &xdr.LedgerCloseMetaV0{
		LedgerHeader: xdr.LedgerHeaderHistoryEntry{Header: xdr.LedgerHeader{LedgerSeq: xdr.Uint32(seq)}}}})
}

func ledgerHash(seq uint32) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("soroindex tutorial ledger %d", seq)))
	return hex.EncodeToString(h[:])
}

func (w *world) result(method string, params json.RawMessage) (any, error) {
	switch method {
	case "getNetwork":
		return rpc.Network{Passphrase: config.Testnet.Passphrase, ProtocolVersion: 23}, nil
	case "getLatestLedger":
		return rpc.LatestLedger{ID: ledgerHash(latestLedger), ProtocolVersion: 23, Sequence: latestLedger}, nil
	case "getLedgers":
		var p struct {
			StartLedger uint32 `json:"startLedger"`
			Pagination  *struct {
				Limit uint32 `json:"limit"`
			} `json:"pagination"`
		}
		if len(params) > 0 {
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
		}
		start, limit := max(p.StartLedger, oldestLedger), uint32(200)
		if p.Pagination != nil && p.Pagination.Limit > 0 {
			limit = p.Pagination.Limit
		}
		page := rpc.LedgersPage{OldestLedger: oldestLedger, LatestLedger: latestLedger}
		for seq, n := start, uint32(0); seq <= latestLedger && n < limit; seq, n = seq+1, n+1 {
			meta, err := ledgerMeta(seq)
			if err != nil {
				return nil, err
			}
			page.Ledgers = append(page.Ledgers, rpc.Ledger{Hash: ledgerHash(seq), Sequence: seq, MetadataXDR: meta})
		}
		return page, nil
	case "getLedgerEntries":
		var p struct {
			Keys []string `json:"keys"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		out := rpc.LedgerEntries{Entries: []rpc.LedgerEntry{}, LatestLedger: latestLedger}
		for _, k := range p.Keys {
			data, ok := w.instances[k]
			if !ok {
				data, ok = w.codes[k]
			}
			if !ok {
				continue
			}
			lu := liveUntil
			out.Entries = append(out.Entries, rpc.LedgerEntry{Key: k, XDR: data, LastModifiedLedgerSeq: 2, LiveUntilLedgerSeq: &lu})
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unsupported method %s", method)
	}
}

func (w *world) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBody)).Decode(&req); err != nil {
		http.Error(rw, "bad request", http.StatusBadRequest)
		return
	}
	res, err := w.result(req.Method, req.Params)
	if err != nil {
		http.Error(rw, err.Error(), http.StatusBadRequest)
		return
	}
	rw.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(rw).Encode(struct { // the client sees a short body if this fails
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  any             `json:"result"`
	}{"2.0", req.ID, res})
}

func (w *world) printSeed(out io.Writer) error {
	if _, err := fmt.Fprintln(out, "contract_id,name"); err != nil {
		return err
	}
	for _, c := range w.contracts {
		if _, err := fmt.Fprintf(out, "%s,%s\n", c.id, c.name); err != nil {
			return err
		}
	}
	return nil
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8545", "listen address")
	dir := flag.String("wasm", "testdata/wasm", "directory with the golden fixture .wasm files")
	printSeed := flag.Bool("print-seed", false, "write the seed CSV to stdout and exit")
	flag.Parse()
	w, err := loadWorld(*dir)
	if err != nil {
		log.Fatal(err)
	}
	if *printSeed {
		if err := w.printSeed(os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	log.Printf("tutorial RPC listening on %s (%d contracts, latest ledger %d)", *addr, len(w.contracts), latestLedger)
	srv := &http.Server{Addr: *addr, Handler: w, ReadHeaderTimeout: 5 * time.Second}
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
