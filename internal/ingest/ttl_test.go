package ingest

import (
	"testing"
)

func liveUntil(t *testing.T, ix *Indexer, id string) (v *int64) {
	t.Helper()
	var n *int64
	if err := ix.Store.DB.QueryRow(`SELECT live_until_ledger FROM contracts WHERE contract_id = ?`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A TTL extension that arrives with no instance change in its ledger must
// still move live_until_ledger, replay must not change it, and an older TTL
// must not shrink it.
func TestLoneTTLExtensionIsApplied(t *testing.T) {
	code, h := wasmFixture(t, "token_full_sep.wasm")
	ix, _ := newIndexer(t, &entryRPC{t: t, latest: 40, code: map[string][]byte{h: code}})
	id := seedCID(1)
	other := seedCID(2)
	kh, err := instanceKeyHash(id)
	if err != nil {
		t.Fatal(err)
	}
	unknown, err := instanceKeyHash(other) // never indexed
	if err != nil {
		t.Fatal(err)
	}
	create := ContractFacts{Ledger: 10, Changes: []Change{instanceChange(t, id, h, Created)}, TTLs: map[[32]byte]uint32{kh: 500}}
	extend := ContractFacts{Ledger: 20, TTLs: map[[32]byte]uint32{kh: 900, unknown: 777}}
	older := ContractFacts{Ledger: 15, TTLs: map[[32]byte]uint32{kh: 600}}

	applyFacts(t, ix, create)
	if got := liveUntil(t, ix, id); got == nil || *got != 500 {
		t.Fatalf("after create live_until = %v, want 500", got)
	}
	applyFacts(t, ix, extend)
	if got := liveUntil(t, ix, id); got == nil || *got != 900 {
		t.Fatalf("lone extension not applied: live_until = %v, want 900", got)
	}
	// Replay of the same and of an older ledger is idempotent.
	applyFacts(t, ix, create, older, extend)
	if got := liveUntil(t, ix, id); got == nil || *got != 900 {
		t.Fatalf("replay changed live_until to %v, want 900", got)
	}
	var n int
	if err := ix.Store.DB.QueryRow(`SELECT count(*) FROM contracts`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("a TTL for an unknown key created or changed rows: count %d, %v", n, err)
	}
	var versions int
	if err := ix.Store.DB.QueryRow(`SELECT count(*) FROM contract_versions`).Scan(&versions); err != nil || versions != 1 {
		t.Fatalf("a TTL extension opened a version: %d, %v", versions, err)
	}
}

// A contract created after the TTL index was built must be found too.
func TestLoneTTLForContractCreatedAfterIndexBuilt(t *testing.T) {
	code, h := wasmFixture(t, "token_full_sep.wasm")
	ix, _ := newIndexer(t, &entryRPC{t: t, latest: 40, code: map[string][]byte{h: code}})
	first, second := seedCID(1), seedCID(2)
	k1, _ := instanceKeyHash(first)
	k2, _ := instanceKeyHash(second)
	applyFacts(t, ix, ContractFacts{Ledger: 10, Changes: []Change{instanceChange(t, first, h, Created)}, TTLs: map[[32]byte]uint32{k1: 100}})
	applyFacts(t, ix, ContractFacts{Ledger: 20, Changes: []Change{instanceChange(t, second, h, Created)}})
	applyFacts(t, ix, ContractFacts{Ledger: 30, TTLs: map[[32]byte]uint32{k2: 800}})
	if got := liveUntil(t, ix, second); got == nil || *got != 800 {
		t.Fatalf("live_until = %v, want 800", got)
	}
}
