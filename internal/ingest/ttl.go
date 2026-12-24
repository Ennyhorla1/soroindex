package ingest

import (
	"context"
	"fmt"

	"github.com/Soroban-CII/soroindex/internal/store"
	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/xdr"
)

// instanceKeyHash returns the TTL key hash of a contract's persistent instance
// entry, the value a TtlEntry carries to name the entry it extends.
func instanceKeyHash(contractID string) ([32]byte, error) {
	raw, err := strkey.Decode(strkey.VersionByteContract, contractID)
	if err != nil || len(raw) != 32 {
		return [32]byte{}, fmt.Errorf("%w: contract id %q", ErrMalformed, contractID)
	}
	var cid xdr.ContractId
	copy(cid[:], raw)
	return ledgerKeyHash(xdr.LedgerKey{Type: xdr.LedgerEntryTypeContractData, ContractData: &xdr.LedgerKeyContractData{
		Contract:   xdr.ScAddress{Type: xdr.ScAddressTypeScAddressTypeContract, ContractId: &cid},
		Key:        xdr.ScVal{Type: xdr.ScValTypeScvLedgerKeyContractInstance},
		Durability: xdr.ContractDataDurabilityPersistent,
	}})
}

// trackInstanceHash remembers a contract's TTL key hash once the TTL index is
// built, so contracts created after the index was loaded are found too.
func (ix *Indexer) trackInstanceHash(id string) {
	ix.ttlMu.Lock()
	defer ix.ttlMu.Unlock()
	if ix.ttlIndex == nil {
		return
	}
	if kh, err := instanceKeyHash(id); err == nil {
		ix.ttlIndex[kh] = id
	}
}

// applyLoneTTLs applies TTL changes to known instances. A TTL extension is
// usually the only change an instance gets in a ledger, so it cannot depend on
// an instance entry arriving in the same ledger. Hashes that belong to no known
// instance (contract data, code, other contracts' entries) are ignored. It runs
// in the caller's batch transaction and keeps the highest live_until value, so
// replay is idempotent.
func (ix *Indexer) applyLoneTTLs(ctx context.Context, tx *store.Tx, f ContractFacts) error {
	if len(f.TTLs) == 0 {
		return nil
	}
	ix.ttlMu.Lock()
	if ix.ttlIndex == nil {
		ids, err := tx.ContractIDs(ctx)
		if err != nil {
			ix.ttlMu.Unlock()
			return err
		}
		idx := make(map[[32]byte]string, len(ids))
		for _, id := range ids {
			if kh, err := instanceKeyHash(id); err == nil {
				idx[kh] = id
			}
		}
		ix.ttlIndex = idx
	}
	type upd struct {
		id  string
		ttl uint32
	}
	var todo []upd
	for kh, ttl := range f.TTLs {
		if id, ok := ix.ttlIndex[kh]; ok {
			todo = append(todo, upd{id, ttl})
		}
	}
	ix.ttlMu.Unlock()
	for _, u := range todo {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, err := tx.RaiseLiveUntil(ctx, u.id, u.ttl); err != nil {
			return err
		}
	}
	return nil
}
