# Find every SEP-41 token

This tutorial answers **"which contracts implement SEP-41?"** with the `sep47idx` CLI and HTTP API. Part 1 runs entirely offline, against a small fixture network built from the golden Wasm in `testdata/wasm`. Part 2 repeats the main steps on testnet.

The index records each answer in one of four trust tiers, and never mixes them ([trust tiers](trust-tiers.md)):

| Tier | Source | Meaning |
|------|--------|---------|
| `declared` | SEP-47 `sep` meta | The contract's Wasm meta says it implements the SEP. Nobody checked. |
| `inferred` | `contractspecv0` + rule file | The contract's interface statically matches the SEP's function types. |
| `verified` | soroban-guard, testnet only | It declares the SEP and passed a conformance suite. Not covered here. |
| `protocol` | Contract kind | A Stellar Asset Contract (SAC) implements SEP-41 by protocol definition. |

!!! note "Where the outputs come from"
    Every output in Part 1 is the standard output of the command above it, from a run of
    `scripts/check_tutorial.py` on 19 December 2026 (commit `120b05c`, Go 1.27.4, darwin/arm64).
    The `docs` workflow reruns those steps on every change and fails if any output differs, so
    they stay true. Log lines that `sync` and `serve` write to standard error are not shown.

    Part 2 needs the network. Its outputs were recorded on 19 December 2026 from the same commit
    against `https://soroban-testnet.stellar.org`. Testnet changes every few seconds, so your
    numbers will differ.

## Part 1: offline

### 1. Build the tools

From a clone of the repository:

```sh
go build -o bin/ ./cmd/sep47idx ./scripts/tutorialrpc
export PATH="$PWD/bin:$PATH"
```

`tutorialrpc` is a fixture RPC server. It serves seven contracts at ledger 10 under the testnet passphrase: one for each golden fixture (two run `token_full_legacy.wasm`) and a native SAC. None of them exists on a real network.

### 2. Check one Wasm file

`inspect` reads a local Wasm file exactly as the indexer would, without a database or the network. `token_partial.wasm` declares SEP-41 but lacks `burn` and `burn_from`:

<!-- tutorial: offline -->
```text
$ sep47idx inspect testdata/wasm/token_partial.wasm
2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880: ok (parser 1), local file testdata/wasm/token_partial.wasm, not indexed
Metadata: [{"key":"sep","value":"41"},{"key":"rsver","value":"1.98.1"},{"key":"rssdkver","value":"28.0.0#48d506712f964094d14176e2f0b02afcd1054567"},{"key":"rssdk_spec_shaking","value":"2"},{"key":"cliver","value":"28.0.0#300aaf69ab100536678bdb641428b06f06b318ea"}]
Interface version: 28 (pre-release 0)
Declared SEP-41 (sep47-meta), token="41", anomaly=none
Inferred SEP-40: mismatch (sep40-v0.1.0), 1 functions matched
  Missing: assets, base, lastprice, price, prices, resolution
  Extra: mint, name, symbol, approve, balance, upgrade, transfer, allowance, __constructor, transfer_from
  Coverage: 1 required OK, 0 optional OK, 10 extra
Inferred SEP-41: partial (sep41-v0.5.2), 8 functions matched
  Missing: burn, burn_from
  Extra: mint, upgrade, __constructor
  Coverage: 8 required OK, 0 optional OK, 3 extra
Inferred SEP-44: partial (sep44-v0.2.1), 8 functions matched
  Missing: burn, burn_from, transfer_memo
  Extra: mint, upgrade, __constructor
  Coverage: 8 required OK, 0 optional OK, 3 extra
Inferred SEP-50: mismatch (sep50-v0.2.0), 2 functions matched
  Missing: approve_for_all, get_approved, is_approved_for_all, owner_of, token_uri
  Mismatched approve: expected (Address, Address, u32, u32) -> (), found (Address, Address, i128, u32) -> ()
  Mismatched balance: expected (Address) -> u64, found (Address) -> i128
  Mismatched transfer: expected (Address, Address, u32) -> (), found (Address, MuxedAddress, i128) -> ()
  Mismatched transfer_from: expected (Address, Address, Address, u32) -> (), found (Address, Address, Address, i128) -> ()
  Extra: mint, upgrade, decimals, allowance, __constructor
  Coverage: 2 required OK, 0 optional OK, 5 extra
Inferred SEP-56: mismatch (sep56-v0.1.2-r1), 8 functions matched
  Missing: burn, burn_from, convert_to_assets, convert_to_shares, deposit, max_deposit, max_mint, max_redeem, max_withdraw, preview_deposit, preview_mint, preview_redeem, preview_withdraw, query_asset, redeem, total_assets, total_supply, withdraw
  Mismatched mint: expected (i128, Address, Address, Address) -> i128, found (Address, i128) -> ()
  Extra: upgrade, __constructor
  Coverage: 8 required OK, 0 optional OK, 2 extra
Inferred SEP-61: mismatch (sep61-v0.0.1), 0 functions matched
  Missing: authorize_trustline, is_authorized, is_eligible
  Extra: mint, name, symbol, approve, balance, upgrade, decimals, transfer, allowance, __constructor, transfer_from
  Coverage: 0 required OK, 0 optional OK, 11 extra
```

The SEP-41 line says `partial`: the contract *declares* SEP-41, and its interface only *partially* matches. The two tiers are reported side by side; neither overrides the other.

### 3. Build an index

Write the fixture network's contract list, start its RPC, and seed a database from the list:

<!-- tutorial: offline -->
```text
$ tutorialrpc -wasm testdata/wasm -print-seed > seed.csv
$ cat seed.csv
contract_id,name
CC5EUYUEOJZODB5U43YVIZBQBTULL2FY75UAVVVPX5YYQ3S7AKUUUNM3,token-full-sep
CCL6VLWVAD4LCB6KIRXFDTKDE7L5LEAVGBB7ALEDYT3HUHELZYTIEYCS,token-full-legacy
CD6Z6DVYT3D5IU55JHPHVPKIBONSCF544G4ZE4PUJ2VESGS4UOYABS3T,token-full-legacy-2
CD3E7OWS75YZH7LPHI3ELBX5WOYV2H4J5XQJKLAR57JZMPZAGY7JKGC5,token-partial
CAMXOX44D7OK2CH5N5NB5EC55WPOG5KQPUSPURAZQSXMXXF6R4RMQAMI,not-token
CDZN2UFRZDUI6H5QLVNMKE2DVJNAAU5US7YJP7L2OCKE6OTZGZNASYZM,multi-sep
CALXPQL5AAUT2EITGAFWEO4RVPXGFPODRKIVJ6EXFHPNNHK6HBLIV3YC,native-sac
$ tutorialrpc -wasm testdata/wasm -addr 127.0.0.1:18545 > tutorialrpc.log 2>&1 &
$ sep47idx sync --network testnet --rpc-url http://127.0.0.1:18545 --db tutorial.db --seed seed.csv
seeded 7 of 7 contracts (0 not found, 0 archived, 0 hash hints differed); fetched 5 wasm; last_ledger 10
```

### 4. Query each tier

<!-- tutorial: offline -->
```text
$ sep47idx query --network testnet --db tutorial.db --implements 41 --tier declared
Tier: declared; 4 contracts on this page
CAMXOX44D7OK2CH5N5NB5EC55WPOG5KQPUSPURAZQSXMXXF6R4RMQAMI  wasm  c51a97e72bb1d51aeebd9c60bfb174fb053a3a76292b9a779707713049eb000c
CC5EUYUEOJZODB5U43YVIZBQBTULL2FY75UAVVVPX5YYQ3S7AKUUUNM3  wasm  1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96
CD3E7OWS75YZH7LPHI3ELBX5WOYV2H4J5XQJKLAR57JZMPZAGY7JKGC5  wasm  2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880
CDZN2UFRZDUI6H5QLVNMKE2DVJNAAU5US7YJP7L2OCKE6OTZGZNASYZM  wasm  82e05acf3bcb83adbc7ca8841fae5f7f412fd0cab61aa84015f94da9dc3fb54d
$ sep47idx query --network testnet --db tutorial.db --implements 41 --tier inferred
Tier: inferred; 3 contracts on this page
CC5EUYUEOJZODB5U43YVIZBQBTULL2FY75UAVVVPX5YYQ3S7AKUUUNM3  wasm  1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96
CCL6VLWVAD4LCB6KIRXFDTKDE7L5LEAVGBB7ALEDYT3HUHELZYTIEYCS  wasm  b9dee7a76d341dcbc318157673752274f908e290e41735ba8c1305a522e5bcc5
CD6Z6DVYT3D5IU55JHPHVPKIBONSCF544G4ZE4PUJ2VESGS4UOYABS3T  wasm  b9dee7a76d341dcbc318157673752274f908e290e41735ba8c1305a522e5bcc5
$ sep47idx query --network testnet --db tutorial.db --implements 41 --tier protocol
Tier: protocol; 1 contracts on this page
CALXPQL5AAUT2EITGAFWEO4RVPXGFPODRKIVJ6EXFHPNNHK6HBLIV3YC  sac  protocol
```

The lists differ, and that is the point:

- **Declared** lists the four contracts whose meta names SEP-41: `token-full-sep`, `token-partial`, `multi-sep` (which declares SEP-40 too) and `not-token` (`CAMXOX…`), whose code has none of the SEP-41 functions. A declaration is only a claim.
- **Inferred** lists the three contracts whose interface matches: `token-full-sep` and both `token-full-legacy` contracts. The legacy ones declare nothing.
- **Protocol** lists only the SAC. A SAC never appears as declared.

### 5. Find the undeclared gap

The *undeclared gap* is code that matches SEP-41's interface but declares nothing. It is always labelled inferred:

<!-- tutorial: offline -->
```text
$ sep47idx gap --network testnet --db tutorial.db --sep 41
Undeclared gap for SEP-41 (inferred: interface matches sep41-v0.5.2, no SEP declared): 2 contracts
CCL6VLWVAD4LCB6KIRXFDTKDE7L5LEAVGBB7ALEDYT3HUHELZYTIEYCS  b9dee7a76d341dcbc318157673752274f908e290e41735ba8c1305a522e5bcc5
CD6Z6DVYT3D5IU55JHPHVPKIBONSCF544G4ZE4PUJ2VESGS4UOYABS3T  b9dee7a76d341dcbc318157673752274f908e290e41735ba8c1305a522e5bcc5
```

### 6. Look at one contract and one Wasm

Flags go before the contract ID or hash. `contract` shows every SEP that has a rule file, by tier:

<!-- tutorial: offline -->
```text
$ sep47idx contract --network testnet --db tutorial.db CD3E7OWS75YZH7LPHI3ELBX5WOYV2H4J5XQJKLAR57JZMPZAGY7JKGC5
CD3E7OWS75YZH7LPHI3ELBX5WOYV2H4J5XQJKLAR57JZMPZAGY7JKGC5 (testnet, wasm), archived=false, as of ledger 10
Wasm: 2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880
Live until ledger: 3000000
Created by transaction: unknown
Created by source account: unknown
SEP-40: declared=false, inferred=mismatch (sep40-v0.1.0), verified=not run, protocol=false
  Missing: assets, base, lastprice, price, prices, resolution
SEP-41: declared=true, inferred=partial (sep41-v0.5.2), verified=not run, protocol=false
  Missing: burn, burn_from
SEP-44: declared=false, inferred=partial (sep44-v0.2.1), verified=not run, protocol=false
  Missing: burn, burn_from, transfer_memo
SEP-50: declared=false, inferred=mismatch (sep50-v0.2.0), verified=not run, protocol=false
  Missing: approve_for_all, get_approved, is_approved_for_all, owner_of, token_uri
  Mismatched approve: expected (Address, Address, u32, u32) -> (), found (Address, Address, i128, u32) -> ()
  Mismatched balance: expected (Address) -> u64, found (Address) -> i128
  Mismatched transfer: expected (Address, Address, u32) -> (), found (Address, MuxedAddress, i128) -> ()
  Mismatched transfer_from: expected (Address, Address, Address, u32) -> (), found (Address, Address, Address, i128) -> ()
SEP-56: declared=false, inferred=mismatch (sep56-v0.1.2-r1), verified=not run, protocol=false
  Missing: burn, burn_from, convert_to_assets, convert_to_shares, deposit, max_deposit, max_mint, max_redeem, max_withdraw, preview_deposit, preview_mint, preview_redeem, preview_withdraw, query_asset, redeem, total_assets, total_supply, withdraw
  Mismatched mint: expected (i128, Address, Address, Address) -> i128, found (Address, i128) -> ()
SEP-61: declared=false, inferred=mismatch (sep61-v0.0.1), verified=not run, protocol=false
  Missing: authorize_trustline, is_authorized, is_eligible
```

`wasm` shows the stored metadata, the declarations and the interface evidence for one hash. This is `not_token.wasm`, which declares SEP-41 and matches none of it:

<!-- tutorial: offline -->
```text
$ sep47idx wasm --network testnet --db tutorial.db c51a97e72bb1d51aeebd9c60bfb174fb053a3a76292b9a779707713049eb000c
c51a97e72bb1d51aeebd9c60bfb174fb053a3a76292b9a779707713049eb000c: ok (parser 1), as of ledger 10
Metadata: [{"key":"sep","value":"41"},{"key":"rsver","value":"1.98.1"},{"key":"rssdkver","value":"28.0.0#48d506712f964094d14176e2f0b02afcd1054567"},{"key":"rssdk_spec_shaking","value":"2"},{"key":"cliver","value":"28.0.0#300aaf69ab100536678bdb641428b06f06b318ea"}]
Interface version: 28 (pre-release 0)
Declared SEP-41 (sep47-meta), token="41", anomaly=none
Inferred SEP-40: mismatch (sep40-v0.1.0), 0 functions matched
  Missing: assets, base, decimals, lastprice, price, prices, resolution
  Extra: add, hello, version
  Coverage: 0 required OK, 0 optional OK, 3 extra
Inferred SEP-41: mismatch (sep41-v0.5.2), 0 functions matched
  Missing: allowance, approve, balance, burn, burn_from, decimals, name, symbol, transfer, transfer_from
  Extra: add, hello, version
  Coverage: 0 required OK, 0 optional OK, 3 extra
Inferred SEP-44: mismatch (sep44-v0.2.1), 0 functions matched
  Missing: allowance, approve, balance, burn, burn_from, decimals, name, symbol, transfer, transfer_from, transfer_memo
  Extra: add, hello, version
  Coverage: 0 required OK, 0 optional OK, 3 extra
Inferred SEP-50: mismatch (sep50-v0.2.0), 0 functions matched
  Missing: approve, approve_for_all, balance, get_approved, is_approved_for_all, name, owner_of, symbol, token_uri, transfer, transfer_from
  Extra: add, hello, version
  Coverage: 0 required OK, 0 optional OK, 3 extra
Inferred SEP-56: mismatch (sep56-v0.1.2-r1), 0 functions matched
  Missing: allowance, approve, balance, burn, burn_from, convert_to_assets, convert_to_shares, decimals, deposit, max_deposit, max_mint, max_redeem, max_withdraw, mint, name, preview_deposit, preview_mint, preview_redeem, preview_withdraw, query_asset, redeem, symbol, total_assets, total_supply, transfer, transfer_from, withdraw
  Extra: add, hello, version
  Coverage: 0 required OK, 0 optional OK, 3 extra
Inferred SEP-61: mismatch (sep61-v0.0.1), 0 functions matched
  Missing: authorize_trustline, is_authorized, is_eligible
  Extra: add, hello, version
  Coverage: 0 required OK, 0 optional OK, 3 extra
Live contracts on this page: 1
CAMXOX44D7OK2CH5N5NB5EC55WPOG5KQPUSPURAZQSXMXXF6R4RMQAMI
```

### 7. Summary numbers

<!-- tutorial: offline -->
```text
$ sep47idx stats --network testnet --db tutorial.db
testnet: last indexed ledger 10; 7 stored contracts, 0 archived
Live: 6 Wasm, 0 Wasm references (0 unresolved), 1 SAC (protocol)
Declared: 4/6 measured contracts, 4/5 used hashes
Undeclared SEP-41 gap (inferred, sep41-v0.5.2): 2 contracts, 1 hashes
Anomalies: map[]
Wasm fetch retry queue: 0; oldest queued ledger: none
Limits (recorded by the last sync): wasm 1MiB, section 256KiB, sections 10000, xdr depth 500, xdr base64 64MiB
```

### 8. The HTTP API

`serve` opens the database read-only. Give it the same `--rpc-url`, because `/v1/health` compares the stored ledger with the RPC's latest one:

<!-- tutorial: offline -->
```text
$ sep47idx serve --network testnet --db tutorial.db --rpc-url http://127.0.0.1:18545 --addr 127.0.0.1:18080 > serve.log 2>&1 &
$ curl -s 'http://127.0.0.1:18080/v1/contracts?implements=41&tier=inferred' | python3 -m json.tool
{
    "contracts": [
        {
            "contract_id": "CC5EUYUEOJZODB5U43YVIZBQBTULL2FY75UAVVVPX5YYQ3S7AKUUUNM3",
            "kind": "wasm",
            "wasm_hash": "1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96",
            "exec_ref": null,
            "archived": false
        },
        {
            "contract_id": "CCL6VLWVAD4LCB6KIRXFDTKDE7L5LEAVGBB7ALEDYT3HUHELZYTIEYCS",
            "kind": "wasm",
            "wasm_hash": "b9dee7a76d341dcbc318157673752274f908e290e41735ba8c1305a522e5bcc5",
            "exec_ref": null,
            "archived": false
        },
        {
            "contract_id": "CD6Z6DVYT3D5IU55JHPHVPKIBONSCF544G4ZE4PUJ2VESGS4UOYABS3T",
            "kind": "wasm",
            "wasm_hash": "b9dee7a76d341dcbc318157673752274f908e290e41735ba8c1305a522e5bcc5",
            "exec_ref": null,
            "archived": false
        }
    ],
    "next_cursor": null,
    "parser_version": "1",
    "tier": "inferred",
    "ruleset_versions": {
        "40": "sep40-v0.1.0",
        "41": "sep41-v0.5.2",
        "44": "sep44-v0.2.1",
        "50": "sep50-v0.2.0",
        "56": "sep56-v0.1.2-r1",
        "61": "sep61-v0.0.1"
    }
}
$ curl -s http://127.0.0.1:18080/v1/seps | python3 -m json.tool
{
    "seps": [
        {
            "sep": 40,
            "declared": 1,
            "inferred": 0,
            "verified": 0,
            "protocol": 0
        },
        {
            "sep": 41,
            "declared": 4,
            "inferred": 3,
            "verified": 0,
            "protocol": 1
        }
    ],
    "next_cursor": null,
    "ruleset_versions": {
        "40": "sep40-v0.1.0",
        "41": "sep41-v0.5.2",
        "44": "sep44-v0.2.1",
        "50": "sep50-v0.2.0",
        "56": "sep56-v0.1.2-r1",
        "61": "sep61-v0.0.1"
    },
    "parser_version": "1",
    "as_of_ledger": 10
}
$ curl -s http://127.0.0.1:18080/v1/health | python3 -m json.tool
{
    "status": "ok",
    "network": "testnet",
    "last_ledger": 10,
    "latest_ledger": 10,
    "lag": 0,
    "last_protocol": null
}
```

Every endpoint and its parameters are in the [HTTP API reference](api.md). Stop the two background servers with `kill %1 %2` when you are done.

## Part 2: testnet

!!! warning "Needs the network"
    The commands in this part call `https://soroban-testnet.stellar.org`. They are not checked in CI.

### 9. Seed from the committed testnet sample

`report/testnet-contracts.csv` is the 2,000-contract sample of the [adoption report](adoption.md), taken on 7 October 2026. Seeding reads each contract's current instance and code:

```text
$ sep47idx sync --network testnet --db testnet.db --seed report/testnet-contracts.csv
seeded 2000 of 2000 contracts (0 not found, 1691 archived, 24 hash hints differed); fetched 510 wasm; last_ledger 6334687
```

It took 15 seconds. 1,691 of the sampled contracts have since been archived; their last known data is kept. 24 contracts now run a different Wasm than the sample recorded.

### 10. Query testnet

```text
$ sep47idx query --network testnet --db testnet.db --implements 41 --tier declared
Tier: declared; 0 contracts on this page
$ sep47idx query --network testnet --db testnet.db --implements 41 --tier inferred | head -6
Tier: inferred; 31 contracts on this page
CA67YT622QTNVJ3SGRQ5MXW3KP3OYI7QY56FXREWEJPMCFGPNF7KXVUR  wasm_ref  b4f3f4681410c48df94bd788d5536d2c61f886c373938d4a68defe076c260097
CADQUDV72JKXSKQHYZNH6R2KVY2N3ZWO6RXM47TWNQGRFXFJPHB42XIS  wasm  a5f6b06ca8fb10a7f3d12ba5fae3361f04a242054757080cf14c375b88e1c898
CAEXK2QQJYJLQPWZKWEPJMHL73VD5PPLJVKC6WMJL3W5YMDQ2EKNMJZJ  wasm  a5f6b06ca8fb10a7f3d12ba5fae3361f04a242054757080cf14c375b88e1c898
CAP552KCTA6PBHLESSV6IQQASKTQW552KJ4IP74DB7RI2HIM5VU4NKQF  wasm  04078f0089f0810945750c7ce500d79200f9cb9658f1fbafec17bd050eee0845
CAT76PQMLGFABA37ETPJDKTYONMY463Z6SINVUMAM7556YKQRPYMKSKL  wasm  f345228dca59c6605789620e9ec62ff4847a0927c33dac7581a955fe746016be
$ sep47idx query --network testnet --db testnet.db --implements 41 --tier protocol
Tier: protocol; 1 contracts on this page
CCVVFAFYCJYOY3EJUDBOQU5TCY2TYG3W4RGIIOLLNVMWL7KWF52RGNVS  sac  protocol
$ sep47idx stats --network testnet --db testnet.db
testnet: last indexed ledger 6334687; 2000 stored contracts, 1691 archived
Live: 279 Wasm, 29 Wasm references (0 unresolved), 1 SAC (protocol)
Declared: 0/305 measured contracts, 0/137 used hashes
Undeclared SEP-41 gap (inferred, sep41-v0.5.2): 31 contracts, 7 hashes
Anomalies: map[]
Limits (recorded by the last sync): wasm 1MiB, section 256KiB, sections 10000, xdr depth 500, xdr base64 64MiB
```

No contract in the sample declares SEP-41, yet 31 have an interface that matches it. All 31 are in the undeclared gap.

## Why the index leads with "inferred"

On mainnet, the [adoption report](adoption.md) of 7 October 2026 found that 13 of 2,178 unique Wasm hashes (0.60%) declare any SEP, and 16 of 141,977 contracts (0.01%). 120 hashes, run by 1,141 contracts, match SEP-41's interface, and 109 of those hashes (1,127 contracts) declare nothing. The index therefore leads with what code matches, and tracks declarations as they are adopted.

## Commands summary

| Goal | CLI command | API endpoint |
|------|-------------|--------------|
| Check a local Wasm | `sep47idx inspect <file.wasm>` | N/A |
| Seed an index | `sep47idx sync --network testnet --db <db> --seed <csv>` | N/A |
| Declared SEP-41 | `sep47idx query --implements 41 --tier declared` | `GET /v1/contracts?implements=41&tier=declared` |
| Inferred SEP-41 | `sep47idx query --implements 41 --tier inferred` | `GET /v1/contracts?implements=41&tier=inferred` |
| Protocol SEP-41 | `sep47idx query --implements 41 --tier protocol` | `GET /v1/contracts?implements=41&tier=protocol` |
| Undeclared gap | `sep47idx gap --sep 41` | N/A |
| One contract | `sep47idx contract <C...>` | `GET /v1/contracts/{id}` |
| One Wasm | `sep47idx wasm <hash>` | `GET /v1/wasm/{hash}` |
| Counts | `sep47idx stats` | `GET /v1/stats`, `GET /v1/seps` |

Every command also takes `--network` and `--db`; see the [CLI reference](cli.md).

## Next steps

- Add `contractmeta!(key="sep", val="41")` to your contract's Rust source to make it `declared` ([for contract authors](contract-authors.md)).
- Read the [trust tiers](trust-tiers.md) for the exact definitions.
