package main

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/xdr"
)

func contractAddr(b byte) xdr.ScAddress {
	var id xdr.ContractId
	id[0] = b
	return xdr.ScAddress{Type: xdr.ScAddressTypeScAddressTypeContract, ContractId: &id}
}

func contractID(t *testing.T, b byte) string {
	t.Helper()
	raw := make([]byte, 32)
	raw[0] = b
	id, err := strkey.Encode(strkey.VersionByteContract, raw)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func instanceData(addr byte, wasm byte, durability xdr.ContractDataDurability) xdr.LedgerEntryData {
	h := xdr.Hash{wasm}
	return xdr.LedgerEntryData{
		Type: xdr.LedgerEntryTypeContractData,
		ContractData: &xdr.ContractDataEntry{
			Contract:   contractAddr(addr),
			Key:        xdr.ScVal{Type: xdr.ScValTypeScvLedgerKeyContractInstance},
			Durability: durability,
			Val: xdr.ScVal{Type: xdr.ScValTypeScvContractInstance, Instance: &xdr.ScContractInstance{
				Executable: xdr.ContractExecutable{Type: xdr.ContractExecutableTypeContractExecutableWasm, WasmHash: &h},
			}},
		},
	}
}

func liveRecord(t *testing.T, typ xdr.BucketEntryType, addr, wasm byte, d xdr.ContractDataDurability) []byte {
	t.Helper()
	le := xdr.LedgerEntry{LastModifiedLedgerSeq: 7, Data: instanceData(addr, wasm, d)}
	var e xdr.BucketEntry
	switch typ {
	case xdr.BucketEntryTypeLiveentry:
		e = xdr.BucketEntry{Type: typ, LiveEntry: &le}
	case xdr.BucketEntryTypeInitentry:
		e = xdr.BucketEntry{Type: typ, LiveEntry: &le}
	case xdr.BucketEntryTypeDeadentry:
		key, err := le.LedgerKey()
		if err != nil {
			t.Fatal(err)
		}
		e = xdr.BucketEntry{Type: typ, DeadEntry: &key}
	}
	b, err := e.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func hotRecord(t *testing.T, typ xdr.HotArchiveBucketEntryType, addr, wasm byte) []byte {
	t.Helper()
	le := xdr.LedgerEntry{LastModifiedLedgerSeq: 7, Data: instanceData(addr, wasm, xdr.ContractDataDurabilityPersistent)}
	e := xdr.HotArchiveBucketEntry{Type: typ}
	if typ == xdr.HotArchiveBucketEntryTypeHotArchiveArchived {
		e.ArchivedEntry = &le
	} else {
		key, err := le.LedgerKey()
		if err != nil {
			t.Fatal(err)
		}
		e.Key = &key
	}
	b, err := e.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func stream(recs ...[]byte) []byte {
	var buf bytes.Buffer
	for _, r := range recs {
		var mark [4]byte
		binary.BigEndian.PutUint32(mark[:], uint32(len(r))|0x80000000) //nolint:gosec // test records are a few hundred bytes
		buf.Write(mark[:])
		buf.Write(r)
	}
	return buf.Bytes()
}

func TestFilterConstantsMatchTheXDR(t *testing.T) {
	if ledgerEntryContractData != int(xdr.LedgerEntryTypeContractData) ||
		scAddressContract != int(xdr.ScAddressTypeScAddressTypeContract) ||
		scvLedgerKeyInstance != int(xdr.ScValTypeScvLedgerKeyContractInstance) ||
		durabilityPersistent != int(xdr.ContractDataDurabilityPersistent) {
		t.Fatal("a filter constant differs from the generated XDR")
	}
}

func TestScanKeepsOnlyPersistentInstances(t *testing.T) {
	other := xdr.BucketEntry{Type: xdr.BucketEntryTypeMetaentry, MetaEntry: &xdr.BucketMetadata{LedgerVersion: 23}}
	meta, err := other.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	data := stream(
		meta,
		liveRecord(t, xdr.BucketEntryTypeLiveentry, 1, 0xaa, xdr.ContractDataDurabilityPersistent),
		liveRecord(t, xdr.BucketEntryTypeInitentry, 2, 0xbb, xdr.ContractDataDurabilityPersistent),
		liveRecord(t, xdr.BucketEntryTypeLiveentry, 3, 0xcc, xdr.ContractDataDurabilityTemporary),
		liveRecord(t, xdr.BucketEntryTypeDeadentry, 4, 0, xdr.ContractDataDurabilityPersistent),
	)
	res, err := scan(bytes.NewReader(data), false)
	if err != nil {
		t.Fatal(err)
	}
	if res.records != 5 || len(res.states) != 3 {
		t.Fatalf("records=%d states=%d, want 5 and 3", res.records, len(res.states))
	}
	if s := res.states[contractID(t, 1)]; s.dead || s.inst.WasmHash[:2] != "aa" || s.inst.Kind != "wasm" {
		t.Fatalf("live entry: %+v", s)
	}
	if _, ok := res.states[contractID(t, 3)]; ok {
		t.Fatal("a temporary entry was kept")
	}
	if s := res.states[contractID(t, 4)]; !s.dead {
		t.Fatalf("dead entry: %+v", s)
	}
}

func TestNewerBucketsShadowOlderOnes(t *testing.T) {
	newer, err := scan(bytes.NewReader(stream(
		liveRecord(t, xdr.BucketEntryTypeLiveentry, 1, 0x02, xdr.ContractDataDurabilityPersistent),
		liveRecord(t, xdr.BucketEntryTypeDeadentry, 2, 0, xdr.ContractDataDurabilityPersistent),
	)), false)
	if err != nil {
		t.Fatal(err)
	}
	older, err := scan(bytes.NewReader(stream(
		liveRecord(t, xdr.BucketEntryTypeLiveentry, 1, 0x01, xdr.ContractDataDurabilityPersistent),
		liveRecord(t, xdr.BucketEntryTypeLiveentry, 2, 0x01, xdr.ContractDataDurabilityPersistent),
	)), false)
	if err != nil {
		t.Fatal(err)
	}
	got := newest([]bucketResult{newer, older})
	if got[contractID(t, 1)].inst.WasmHash[:2] != "02" {
		t.Fatalf("upgraded contract kept the old hash: %+v", got[contractID(t, 1)])
	}
	if !got[contractID(t, 2)].dead {
		t.Fatal("a newer DEADENTRY did not shadow an older live entry")
	}
}

func TestHotArchiveRecordsAreClassified(t *testing.T) {
	res, err := scan(bytes.NewReader(stream(
		hotRecord(t, xdr.HotArchiveBucketEntryTypeHotArchiveArchived, 5, 0xdd),
		hotRecord(t, xdr.HotArchiveBucketEntryTypeHotArchiveLive, 6, 0),
	)), true)
	if err != nil {
		t.Fatal(err)
	}
	if s := res.states[contractID(t, 5)]; s.dead || s.inst.WasmHash[:2] != "dd" {
		t.Fatalf("archived entry: %+v", s)
	}
	if s := res.states[contractID(t, 6)]; !s.dead {
		t.Fatalf("restored marker: %+v", s)
	}
}

func TestScanRefusesAnOversizedRecord(t *testing.T) {
	var mark [4]byte
	binary.BigEndian.PutUint32(mark[:], uint32(maxRecord+1)|0x80000000)
	if _, err := scan(bytes.NewReader(mark[:]), false); err == nil {
		t.Fatal("an oversized record was accepted")
	}
}
