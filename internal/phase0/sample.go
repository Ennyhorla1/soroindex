package phase0

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/Soroban-CII/soroindex/internal/ingest"
	"github.com/Soroban-CII/soroindex/internal/rpc"
	"github.com/stellar/go-stellar-sdk/xdr"
)

// SampleConfig controls the testnet sample.
type SampleConfig struct {
	Target   int    // contracts wanted; default 2000
	Strata   int    // equal ledger windows across retention; default 20
	PageSize uint32 // ledgers per getLedgers call; default 10 (testnet meta is large)
	// MaxLedgersPerStratum stops a quiet stratum from scanning forever.
	// Default: the whole stratum.
	MaxLedgersPerStratum uint32
	// XDR bounds every base64 XDR string the sample decodes: each ledger's
	// metadata and each sampled instance entry. RunTestnet sets it from
	// Options; a zero XDRBudget is the shipped default.
	XDR ingest.XDRBudget
}

func (c SampleConfig) withDefaults() SampleConfig {
	if c.Target <= 0 {
		c.Target = 2000
	}
	if c.Strata <= 0 {
		c.Strata = 20
	}
	if c.PageSize == 0 || c.PageSize > rpc.MaxLedgersLimit {
		c.PageSize = 10
	}
	return c
}

// SampleStats records how the sample was drawn, for the report.
type SampleStats struct {
	OldestLedger, LatestLedger uint32
	Strata                     int
	LedgersScanned             int
	PerStratum                 []int         // contracts first seen in each stratum
	SkippedEntries             int           // instance entries that failed to decode
	RetentionGaps              []LedgerRange `json:"retention_gaps,omitempty"`
	// PerStratumScanned, PerStratumLedgers and PerStratumEncountered
	// record, for each stratum, how many ledgers were scanned, how many of
	// its planned ledgers were still retained, and how many contracts not
	// seen in an earlier stratum the scanned ledgers touched, taken into
	// the sample or not. Together they estimate how many population
	// contracts each sampled contract stands for (see StratumWeights).
	// Summaries written before these fields existed have none of them, and
	// their interval is the unweighted one.
	PerStratumScanned     []int `json:"per_stratum_ledgers_scanned,omitempty"`
	PerStratumLedgers     []int `json:"per_stratum_ledgers_retained,omitempty"`
	PerStratumEncountered []int `json:"per_stratum_contracts_encountered,omitempty"`
}

// StratumWeights returns, for each stratum, the number of population
// contracts one sampled contract stands for. Every stratum gets the same
// quota whatever its size, so without these weights a busy stratum is
// under-represented and a quiet one over-represented, and a declare rate
// that differs between them biases the pooled rate.
//
// A stratum's population is estimated as the contracts its scanned ledgers
// touched, scaled up from the ledgers scanned to the ledgers retained; the
// weight divides that by the contracts it gave. Counting every contract
// the scanned ledgers touched, not only those taken, matters: the sampler
// reads whole pages, so it usually scans past the ledger where the quota
// filled, and dividing by the ledgers scanned alone would understate a
// busy stratum. The estimate assumes contracts first appear at an even
// rate within a stratum, which is what narrow strata are for. A stratum
// scanned to its end weighs exactly 1. It returns nil for a summary
// recorded before the per-stratum counts existed.
func (st SampleStats) StratumWeights() []float64 {
	n := len(st.PerStratum)
	if len(st.PerStratumScanned) != n || len(st.PerStratumLedgers) != n || len(st.PerStratumEncountered) != n {
		return nil
	}
	w := make([]float64, n)
	for s := range w {
		if st.PerStratumScanned[s] > 0 && st.PerStratum[s] > 0 {
			population := float64(st.PerStratumEncountered[s]) * float64(st.PerStratumLedgers[s]) / float64(st.PerStratumScanned[s])
			w[s] = population / float64(st.PerStratum[s])
		}
	}
	return w
}

// LedgerRange records planned sample coverage lost to RPC retention, inclusively.
type LedgerRange struct {
	From uint32 `json:"from"`
	To   uint32 `json:"to"`
}

const maxRetentionRetries = 3

// SampleTestnet draws contracts from the RPC retention window. The window is
// split into equal strata; each stratum is scanned from its start until it
// has contributed its share (Target/Strata, rounded up) of contracts not
// seen before, or it ends. A contract is any contract whose instance entry
// was created or updated in a scanned ledger.
//
// This samples by activity: a contract that changes its instance often is
// more likely to be drawn than an idle one. The report says so.
func SampleTestnet(ctx context.Context, c ingest.RPC, cfg SampleConfig, log *slog.Logger) ([]string, SampleStats, error) {
	cfg = cfg.withDefaults()
	latest, err := c.GetLatestLedger(ctx)
	if err != nil {
		return nil, SampleStats{}, err
	}
	// A successful call reports the retention window; error text is never parsed.
	probe, err := c.GetLedgers(ctx, rpc.LedgersRequest{StartLedger: latest.Sequence, Limit: 1})
	if err != nil {
		return nil, SampleStats{}, fmt.Errorf("probe retention window: %w", err)
	}
	st := SampleStats{OldestLedger: probe.OldestLedger, LatestLedger: latest.Sequence, Strata: cfg.Strata}
	if st.OldestLedger == 0 || st.OldestLedger > st.LatestLedger {
		return nil, st, fmt.Errorf("RPC reported retention window %d..%d", st.OldestLedger, st.LatestLedger)
	}
	span := st.LatestLedger - st.OldestLedger + 1
	retainedFrom := st.OldestLedger
	quota := (cfg.Target + cfg.Strata - 1) / cfg.Strata
	seen := map[string]bool{}
	var ids []string
	for s := 0; s < cfg.Strata && len(ids) < cfg.Target; s++ {
		from := st.OldestLedger + stratumOffset(span, s, cfg.Strata)
		end := st.OldestLedger + stratumOffset(span, s+1, cfg.Strata) - 1 // the planned stratum, before any scan cap
		to := end
		if cfg.MaxLedgersPerStratum > 0 && to-from+1 > cfg.MaxLedgersPerStratum {
			to = from + cfg.MaxLedgersPerStratum - 1
		}
		got := 0
		scanned := 0
		encountered := map[string]bool{} // contracts not seen in an earlier stratum, taken or not
		retries := 0
		for next := from; next <= to && got < quota && len(ids) < cfg.Target; {
			if err := ctx.Err(); err != nil {
				return nil, st, err
			}
			if next < retainedFrom {
				gap := LedgerRange{From: next, To: min(retainedFrom-1, to)}
				st.RetentionGaps = append(st.RetentionGaps, gap)
				log.LogAttrs(ctx, slog.LevelWarn, "phase0 sampling retention gap",
					slog.Uint64("from", uint64(gap.From)), slog.Uint64("to", uint64(gap.To)))
				next = retainedFrom
				if next > to {
					break
				}
			}
			limit := min(cfg.PageSize, to-next+1)
			page, err := c.GetLedgers(ctx, rpc.LedgersRequest{StartLedger: next, Limit: limit})
			if err != nil {
				if ctx.Err() != nil {
					return nil, st, ctx.Err()
				}
				var rpcErr *rpc.Error
				if errors.As(err, &rpcErr) && rpcErr.Code == -32600 && retries < maxRetentionRetries {
					// A range error has no structured bounds. Confirm expiry with a
					// successful window probe instead of interpreting its message.
					window, probeErr := (&ingest.LedgerSource{RPC: c}).Window(ctx)
					if probeErr != nil {
						return nil, st, fmt.Errorf("stratum %d ledgers %d+%d: %w; retention refresh: %w", s, next, limit, err, probeErr)
					}
					if window.Oldest > next {
						retainedFrom = window.Oldest
						retries++
						continue
					}
				}
				return nil, st, fmt.Errorf("stratum %d ledgers %d+%d: %w", s, next, limit, err)
			}
			retries = 0
			before := next
			for _, l := range page.Ledgers {
				if l.Sequence > to {
					break
				}
				st.LedgersScanned++
				scanned++
				var m xdr.LedgerCloseMeta
				if err := ingest.UnmarshalBase64(l.MetadataXDR, &m, cfg.XDR.LedgerMeta()); err != nil {
					return nil, st, fmt.Errorf("ledger %d meta: %w", l.Sequence, err)
				}
				f, err := ingest.ExtractContractFacts(m)
				if err != nil {
					return nil, st, fmt.Errorf("ledger %d: %w", l.Sequence, err)
				}
				st.SkippedEntries += len(f.Skipped)
				for _, in := range f.Instances {
					if !seen[in.ContractID] {
						encountered[in.ContractID] = true
					}
					if seen[in.ContractID] || got >= quota || len(ids) >= cfg.Target {
						continue
					}
					seen[in.ContractID] = true
					ids = append(ids, in.ContractID)
					got++
				}
				next = l.Sequence + 1
			}
			if next == before {
				break // the page held nothing in this stratum: stop rather than loop
			}
		}
		st.PerStratum = append(st.PerStratum, got)
		st.PerStratumScanned = append(st.PerStratumScanned, scanned)
		st.PerStratumEncountered = append(st.PerStratumEncountered, len(encountered))
		retained := 0
		if start := max(from, retainedFrom); start <= end {
			retained = int(end - start + 1)
		}
		st.PerStratumLedgers = append(st.PerStratumLedgers, retained)
		log.LogAttrs(ctx, slog.LevelInfo, "phase0 stratum", slog.Int("stratum", s), slog.Int("contracts", got),
			slog.Uint64("from", uint64(from)), slog.Uint64("to", uint64(to)))
	}
	return ids, st, nil
}

// stratumOffset returns floor(span*i/n): where stratum i of n starts,
// relative to the oldest ledger. For 0 <= i <= n it lies in [0, span], so it
// always fits a uint32.
func stratumOffset(span uint32, i, n int) uint32 {
	if n <= 0 || i <= 0 {
		return 0
	}
	if i >= n {
		return span
	}
	off := int64(span) * int64(i) / int64(n)
	return uint32(off) // #nosec G115 -- 0 <= off <= span, checked above
}

// CurrentInstances fetches each contract's current instance entry. A
// contract the node does not return, or whose instance TTL has passed, is
// marked Archived. lim bounds each entry before it is decoded.
func CurrentInstances(ctx context.Context, c ingest.RPC, ids []string, lim ingest.XDRLimits) ([]Contract, uint32, error) {
	keyToID := map[string]string{}
	keys := make([]string, 0, len(ids))
	for _, id := range ids {
		k, err := ingest.InstanceKey(id)
		if err != nil {
			return nil, 0, err
		}
		keyToID[k] = id
		keys = append(keys, k)
	}
	found := map[string]Contract{}
	var latest uint32
	for start := 0; start < len(keys); start += rpc.MaxLedgerEntryKeys {
		res, err := c.GetLedgerEntries(ctx, keys[start:min(start+rpc.MaxLedgerEntryKeys, len(keys))])
		if err != nil {
			return nil, 0, fmt.Errorf("fetch instances: %w", err)
		}
		latest = max(latest, res.LatestLedger)
		for _, e := range res.Entries {
			id := keyToID[e.Key]
			if id == "" {
				return nil, 0, fmt.Errorf("node returned unrequested key %s", e.Key)
			}
			if e.LiveUntilLedgerSeq != nil && *e.LiveUntilLedgerSeq < res.LatestLedger {
				continue
			}
			data, err := ingest.DecodeLedgerEntryDataBase64(e.XDR, lim)
			if err != nil || data.Type != xdr.LedgerEntryTypeContractData {
				return nil, 0, fmt.Errorf("instance %s: undecodable (%v)", id, err)
			}
			inst, err := ingest.DecodeInstance(*data.ContractData)
			if err != nil {
				return nil, 0, fmt.Errorf("instance %s: %w", id, err)
			}
			found[id] = fromInstance(inst)
		}
	}
	out := make([]Contract, 0, len(ids))
	for _, id := range ids {
		if ct, ok := found[id]; ok {
			out = append(out, ct)
		} else {
			out = append(out, Contract{ID: id, Archived: true})
		}
	}
	return out, latest, nil
}
