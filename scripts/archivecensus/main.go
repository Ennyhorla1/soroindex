// Command archivecensus lists every contract instance on a network from a
// public Stellar history archive, without BigQuery.
//
// The Hubble export (scripts/hubble-export.sql, Q2) needs a Google Cloud
// account. A history archive needs nothing: every checkpoint publishes the
// complete ledger state as gzipped XDR buckets. This command reads the latest
// checkpoint's live bucket list and its hot archive (evicted persistent
// entries), keeps the newest state of each persistent contract-instance key,
// and writes one CSV row per contract. The CSV is a valid `sync --seed` and
// `seed --check` input: those read contract_id and wasm_hash and ignore the
// other columns.
//
// Usage:
//
//	archivecensus -archive https://history.stellar.org/prd/core-live/core_live_001 \
//	    -network mainnet -out mainnet-contracts.csv
//
// Every bucket is checked against its hash (SHA-256 of the uncompressed
// bytes) before its entries are used, and the archive's network passphrase
// must match -network. Nothing is executed and only the xdr and strkey
// packages of go-stellar-sdk are used. Bucket records are filtered on their
// first 60 bytes, so only contract-instance entries are fully decoded.
package main

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/ingest"
	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/xdr"
)

// maxRecord bounds one bucket record. The largest ledger entry is a contract
// code entry, capped by the network at well under this; a longer record
// means a corrupt or hostile file and stops the run.
const maxRecord = 16 << 20

// XDR discriminants read straight from record bytes by the filter. They are
// checked against the generated constants in main_test.go.
const (
	ledgerEntryContractData = 6
	scAddressContract       = 1
	scvLedgerKeyInstance    = 20
	durabilityPersistent    = 1
)

// state is the newest record of one instance key in one bucket: a key-only
// record (DEADENTRY in the live list, HOT_ARCHIVE_LIVE in the hot archive)
// or the instance as ingest.DecodeInstance reads it during sync.
type state struct {
	dead bool
	inst ingest.Instance
}

type has struct {
	Version           int     `json:"version"`
	CurrentLedger     uint32  `json:"currentLedger"`
	NetworkPassphrase string  `json:"networkPassphrase"`
	CurrentBuckets    []level `json:"currentBuckets"`
	HotArchiveBuckets []level `json:"hotArchiveBuckets"`
}

type level struct {
	Curr string `json:"curr"`
	Snap string `json:"snap"`
}

// Summary is printed as JSON on stderr when the run ends.
type Summary struct {
	Archive        string         `json:"archive"`
	Checkpoint     uint32         `json:"checkpoint_ledger"`
	LiveBuckets    int            `json:"live_buckets"`
	HotBuckets     int            `json:"hot_archive_buckets"`
	CompressedB    int64          `json:"compressed_bytes"`
	UncompressedB  int64          `json:"uncompressed_bytes"`
	Records        int64          `json:"records"`
	Contracts      int            `json:"contracts"`
	Live           int            `json:"live"`
	Archived       int            `json:"archived"`
	ByKind         map[string]int `json:"by_kind"`
	DistinctHashes int            `json:"distinct_wasm_hashes"`
	Elapsed        string         `json:"elapsed"`
}

func main() {
	archive := flag.String("archive", "https://history.stellar.org/prd/core-live/core_live_001", "history archive root URL")
	network := flag.String("network", "mainnet", "mainnet or testnet; the archive's passphrase must match")
	out := flag.String("out", "", "CSV to write (required)")
	parallel := flag.Int("parallel", 6, "buckets downloaded at once")
	flag.Parse()
	if *out == "" || *parallel < 1 || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	net, err := config.NetworkByName(*network)
	if err != nil {
		fmt.Fprintf(os.Stderr, "archivecensus: %v\n", err)
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	sum, err := run(ctx, strings.TrimRight(*archive, "/"), net.Passphrase, *out, *parallel)
	if err != nil {
		fmt.Fprintf(os.Stderr, "archivecensus: %v\n", err)
		os.Exit(1)
	}
	enc := json.NewEncoder(os.Stderr)
	enc.SetIndent("", "  ")
	_ = enc.Encode(sum) // stderr; nothing to do if it fails
}

func run(ctx context.Context, root, passphrase, out string, parallel int) (Summary, error) {
	began := time.Now()
	client := &http.Client{Timeout: 30 * time.Minute}
	var h has
	if err := getJSON(ctx, client, root+"/.well-known/stellar-history.json", &h); err != nil {
		return Summary{}, err
	}
	if h.NetworkPassphrase != passphrase {
		return Summary{}, fmt.Errorf("archive passphrase %q, want %q", h.NetworkPassphrase, passphrase)
	}
	// Newest first: level 0 before level 1, curr before snap within a level.
	live, hot := ordered(h.CurrentBuckets), ordered(h.HotArchiveBuckets)
	all := append(append([]string{}, live...), hot...)
	results := make([]bucketResult, len(all))
	sem := make(chan struct{}, parallel)
	var wg sync.WaitGroup
	for i, b := range all {
		wg.Add(1)
		go func(i int, b string, isHot bool) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = readBucket(ctx, client, root, b, isHot)
		}(i, b, i >= len(live))
	}
	wg.Wait()
	sum := Summary{Archive: root, Checkpoint: h.CurrentLedger, LiveBuckets: len(live), HotBuckets: len(hot), ByKind: map[string]int{}}
	for i, r := range results {
		if r.err != nil {
			return Summary{}, fmt.Errorf("bucket %s: %w", all[i], r.err)
		}
		sum.CompressedB += r.compressed
		sum.UncompressedB += r.uncompressed
		sum.Records += r.records
	}
	// Each list is read newest bucket first, so the first record of a key is
	// its current state there. A live instance comes from the live list.
	// Eviction writes a DEADENTRY to the live list and an ARCHIVED record to
	// the hot archive, so a key the live list holds dead (or never saw) is
	// an evicted instance when the hot archive's newest record is ARCHIVED.
	liveState, hotState := newest(results[:len(live)]), newest(results[len(live):])
	final := map[string]ingest.Instance{}
	archived := map[string]bool{}
	for id, s := range liveState {
		if !s.dead {
			final[id] = s.inst
		}
	}
	for id, s := range hotState {
		if _, ok := final[id]; !ok && !s.dead {
			final[id] = s.inst
			archived[id] = true
		}
	}

	ids := make([]string, 0, len(final))
	for id := range final {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	f, err := os.Create(out) // #nosec G304 -- operator-chosen output path
	if err != nil {
		return Summary{}, err
	}
	w := csv.NewWriter(f)
	_ = w.Write([]string{"contract_id", "kind", "archived", "wasm_hash", "exec_ref_owner", "exec_ref_tag"})
	hashes := map[string]bool{}
	for _, id := range ids {
		in := final[id]
		sum.ByKind[string(in.Kind)]++
		if archived[id] {
			sum.Archived++
		} else {
			sum.Live++
		}
		if in.WasmHash != "" {
			hashes[in.WasmHash] = true
		}
		_ = w.Write([]string{id, string(in.Kind), fmt.Sprint(archived[id]), in.WasmHash, in.RefOwner, in.RefTag})
	}
	w.Flush()
	if err := errors.Join(w.Error(), f.Close()); err != nil {
		return Summary{}, fmt.Errorf("write %s: %w", out, err)
	}
	sum.Contracts = len(ids)
	sum.DistinctHashes = len(hashes)
	sum.Elapsed = time.Since(began).Round(time.Second).String()
	return sum, nil
}

// newest keeps, for each key, its record in the first bucket that has one.
func newest(rs []bucketResult) map[string]state {
	out := map[string]state{}
	for _, r := range rs {
		for id, s := range r.states {
			if _, ok := out[id]; !ok {
				out[id] = s
			}
		}
	}
	return out
}

func ordered(levels []level) []string {
	var out []string
	for _, l := range levels {
		for _, b := range []string{l.Curr, l.Snap} {
			if b != "" && strings.Trim(b, "0") != "" {
				out = append(out, b)
			}
		}
	}
	return out
}

type bucketResult struct {
	states       map[string]state
	compressed   int64
	uncompressed int64
	records      int64
	err          error
}

func readBucket(ctx context.Context, client *http.Client, root, hash string, hot bool) bucketResult {
	if len(hash) != 64 {
		return bucketResult{err: fmt.Errorf("bad bucket hash %q", hash)}
	}
	url := fmt.Sprintf("%s/bucket/%s/%s/%s/bucket-%s.xdr.gz", root, hash[0:2], hash[2:4], hash[4:6], hash)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return bucketResult{err: err}
	}
	resp, err := client.Do(req) // #nosec G107 -- URL built from the operator's archive root and a hex hash
	if err != nil {
		return bucketResult{err: err}
	}
	defer func() { _ = resp.Body.Close() }() // read-only body; nothing to recover
	if resp.StatusCode != http.StatusOK {
		return bucketResult{err: fmt.Errorf("GET %s: %s", url, resp.Status)}
	}
	counted := &countingReader{r: resp.Body}
	gz, err := gzip.NewReader(bufio.NewReaderSize(counted, 1<<20))
	if err != nil {
		return bucketResult{err: err}
	}
	digest := sha256.New()
	res, err := scan(io.TeeReader(gz, digest), hot)
	if err != nil {
		return bucketResult{err: err}
	}
	if got := hex.EncodeToString(digest.Sum(nil)); got != hash {
		return bucketResult{err: fmt.Errorf("content hash %s does not match the bucket name", got)}
	}
	res.compressed = counted.n
	return res
}

// scan reads XDR record-marked bucket entries and keeps the newest state of
// each persistent contract-instance key in this bucket. Within one bucket a
// key appears at most once, so "newest" only matters across buckets.
func scan(r io.Reader, hot bool) (bucketResult, error) {
	br := bufio.NewReaderSize(r, 4<<20)
	res := bucketResult{states: map[string]state{}}
	var mark [4]byte
	buf := make([]byte, 0, 64<<10)
	for {
		if _, err := io.ReadFull(br, mark[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return res, nil
			}
			return res, fmt.Errorf("record mark: %w", err)
		}
		n := binary.BigEndian.Uint32(mark[:]) &^ 0x80000000
		if n > maxRecord {
			return res, fmt.Errorf("record of %d bytes exceeds %d", n, maxRecord)
		}
		if cap(buf) < int(n) {
			buf = make([]byte, n)
		}
		rec := buf[:n]
		if _, err := io.ReadFull(br, rec); err != nil {
			return res, fmt.Errorf("record body: %w", err)
		}
		res.records++
		res.uncompressed += int64(4 + n)
		id, s, ok, err := classify(rec, hot)
		if err != nil {
			return res, err
		}
		if ok {
			res.states[id] = s
		}
	}
}

// classify returns the contract and state of a persistent instance record,
// and ok=false for every other record. Live-list entry types: -1 meta,
// 0 live, 1 dead, 2 init. Hot-archive types: -1 meta, 0 archived, 1 live
// (restored). Offsets follow BucketEntry/HotArchiveBucketEntry, LedgerEntry
// and ContractDataEntry in Stellar-ledger-entries.x.
func classify(rec []byte, hot bool) (string, state, bool, error) {
	if len(rec) < 4 {
		return "", state{}, false, nil
	}
	// The entry type is an XDR int32; the types used here are 0, 1 and 2,
	// which read the same as uint32, and -1 (meta) matches no case.
	switch t := binary.BigEndian.Uint32(rec); {
	case t == 1:
		// Live DEADENTRY or hot HOT_ARCHIVE_LIVE: a LedgerKey of type,
		// ScAddress (type, hash), ScVal key type and durability.
		if len(rec) < 52 || u32(rec, 4) != ledgerEntryContractData || u32(rec, 8) != scAddressContract ||
			u32(rec, 44) != scvLedgerKeyInstance || u32(rec, 48) != durabilityPersistent {
			return "", state{}, false, nil
		}
		id, err := strkey.Encode(strkey.VersionByteContract, rec[12:44])
		return id, state{dead: true}, err == nil, err
	case t == 0 || (!hot && t == 2):
		// Live LIVEENTRY/INITENTRY or hot HOT_ARCHIVE_ARCHIVED: a LedgerEntry
		// of lastModified, data type, ext, ScAddress, key and durability.
		if len(rec) < 60 || u32(rec, 8) != ledgerEntryContractData || u32(rec, 16) != scAddressContract ||
			u32(rec, 52) != scvLedgerKeyInstance || u32(rec, 56) != durabilityPersistent {
			return "", state{}, false, nil
		}
		var le xdr.LedgerEntry
		if err := le.UnmarshalBinary(rec[4:]); err != nil {
			return "", state{}, false, fmt.Errorf("decode instance entry: %w", err)
		}
		cd, ok := le.Data.GetContractData()
		if !ok {
			return "", state{}, false, fmt.Errorf("instance-shaped record is not contract data")
		}
		inst, err := ingest.DecodeInstance(cd)
		if err != nil {
			return "", state{}, false, err
		}
		return inst.ContractID, state{inst: inst}, true, nil
	default:
		return "", state{}, false, nil
	}
}

func u32(b []byte, off int) uint32 { return binary.BigEndian.Uint32(b[off:]) }

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func getJSON(ctx context.Context, client *http.Client, url string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req) // #nosec G107 -- operator-chosen archive URL
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }() // read-only body; nothing to recover
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v)
}
