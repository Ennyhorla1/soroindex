# Cookbook

The [API reference](api.md) lists endpoints one at a time. These recipes show which calls to combine for four common integrations, and which [trust tier](trust-tiers.md) each one relies on. Each recipe uses curl, the CLI and the Go client in [`pkg/client`](https://pkg.go.dev/github.com/Soroban-CII/soroindex/pkg/client).

| Recipe | Tier it relies on | What that tier does not prove |
| --- | --- | --- |
| [A wallet listing SEP-41 tokens](#1-a-wallet-listing-sep-41-tokens) | `inferred` and `protocol` | That the functions behave as SEP-41 says, or that the contract is safe to hold value in |
| [An explorer showing tiers and history](#2-an-explorer-showing-a-contracts-tiers-and-history) | All four, shown separately | That a declaration is true. That a verified pass is an audit |
| [A researcher exporting the undeclared gap](#3-a-researcher-exporting-the-undeclared-gap) | `inferred` | That the authors meant to implement SEP-41 |
| [A monitor watching upgrades](#4-a-monitor-watching-upgrades) | Version history, no SEP tier | What the new code does, or whether it is safe |

Recipes 1 to 3 run against the fixture network that the [tutorial](tutorial_sep41.md) uses, so anyone can reproduce them without a network connection. `scripts/check_tutorial.py docs/cookbook.md` reruns them in CI and fails if any output changes. Recipe 4 needs real upgrades, so it was captured from public testnet on 20 December 2026.

The Go code in each recipe is an `Example` function in [`pkg/client/example_cookbook_test.go`](https://github.com/Soroban-CII/soroindex/blob/main/pkg/client/example_cookbook_test.go). It compiles with every `go test` run. It has no `// Output:` check because it needs a running server. The output shown under each one was printed against the server started below, on 20 December 2026.

## Start the fixture network

`tutorialrpc` serves seven fixture contracts at ledger 10. None of them is a real testnet contract. Seed an index from it and serve the index:

<!-- tutorial: offline -->
```text
$ tutorialrpc -wasm testdata/wasm -print-seed > seed.csv
$ tutorialrpc -wasm testdata/wasm -addr 127.0.0.1:18545 > tutorialrpc.log 2>&1 &
$ sep47idx sync --network testnet --rpc-url http://127.0.0.1:18545 --db cookbook.db --seed seed.csv
seeded 7 of 7 contracts (0 not found, 0 archived, 0 hash hints differed); fetched 5 wasm; last_ledger 10
$ sep47idx serve --network testnet --db cookbook.db --rpc-url http://127.0.0.1:18545 --addr 127.0.0.1:18080 > serve.log 2>&1 &
```

## 1. A wallet listing SEP-41 tokens

A wallet wants to offer only contracts it can call as SEP-41 tokens. Two tiers answer that:

- `inferred`: the contract's interface has every SEP-41 function with the right types.
- `protocol`: the contract is a Stellar Asset Contract, which implements SEP-41 by protocol definition.

Do not use `declared` for this. A declaration is the author's claim, and nothing checks it. In the fixture network, `not-token` (`CAMXOX…`) declares SEP-41 but has none of its functions:

<!-- tutorial: offline -->
```text
$ sep47idx query --network testnet --db cookbook.db --implements 41 --tier declared
Tier: declared; 4 contracts on this page
CAMXOX44D7OK2CH5N5NB5EC55WPOG5KQPUSPURAZQSXMXXF6R4RMQAMI  wasm  c51a97e72bb1d51aeebd9c60bfb174fb053a3a76292b9a779707713049eb000c
CC5EUYUEOJZODB5U43YVIZBQBTULL2FY75UAVVVPX5YYQ3S7AKUUUNM3  wasm  1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96
CD3E7OWS75YZH7LPHI3ELBX5WOYV2H4J5XQJKLAR57JZMPZAGY7JKGC5  wasm  2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880
CDZN2UFRZDUI6H5QLVNMKE2DVJNAAU5US7YJP7L2OCKE6OTZGZNASYZM  wasm  82e05acf3bcb83adbc7ca8841fae5f7f412fd0cab61aa84015f94da9dc3fb54d
$ sep47idx query --network testnet --db cookbook.db --implements 41 --tier inferred
Tier: inferred; 3 contracts on this page
CC5EUYUEOJZODB5U43YVIZBQBTULL2FY75UAVVVPX5YYQ3S7AKUUUNM3  wasm  1645f559c74fd1adc0fb0b27ed2005e1b272cdfc3a40b55d05e696417c0cae96
CCL6VLWVAD4LCB6KIRXFDTKDE7L5LEAVGBB7ALEDYT3HUHELZYTIEYCS  wasm  b9dee7a76d341dcbc318157673752274f908e290e41735ba8c1305a522e5bcc5
CD6Z6DVYT3D5IU55JHPHVPKIBONSCF544G4ZE4PUJ2VESGS4UOYABS3T  wasm  b9dee7a76d341dcbc318157673752274f908e290e41735ba8c1305a522e5bcc5
```

Over HTTP, query both tiers. Follow `next_cursor` until it is `null`; each page holds up to 50 contracts by default, and 500 at most with `limit`:

<!-- tutorial: offline -->
```text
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
$ curl -s 'http://127.0.0.1:18080/v1/contracts?implements=41&tier=protocol' | python3 -m json.tool
{
    "contracts": [
        {
            "contract_id": "CALXPQL5AAUT2EITGAFWEO4RVPXGFPODRKIVJ6EXFHPNNHK6HBLIV3YC",
            "kind": "sac",
            "wasm_hash": null,
            "exec_ref": null,
            "archived": false
        }
    ],
    "next_cursor": null,
    "parser_version": "1",
    "tier": "protocol"
}
```

With the Go client, `ContractsIterator` follows the cursor for you:

```go
c := client.NewClient("http://127.0.0.1:18080")
for _, tier := range []string{"inferred", "protocol"} {
	it := c.ContractsIterator(ctx, client.ContractsFilter{Implements: []int{41}, Tier: tier})
	for it.Next() {
		for _, k := range it.Contracts() {
			fmt.Println(tier, k.ID, k.Kind)
		}
	}
	if err := it.Err(); err != nil {
		log.Fatal(err)
	}
}
```

```text
inferred CC5EUYUEOJZODB5U43YVIZBQBTULL2FY75UAVVVPX5YYQ3S7AKUUUNM3 wasm
inferred CCL6VLWVAD4LCB6KIRXFDTKDE7L5LEAVGBB7ALEDYT3HUHELZYTIEYCS wasm
inferred CD6Z6DVYT3D5IU55JHPHVPKIBONSCF544G4ZE4PUJ2VESGS4UOYABS3T wasm
protocol CALXPQL5AAUT2EITGAFWEO4RVPXGFPODRKIVJ6EXFHPNNHK6HBLIV3YC sac
```

**What this does not prove.** `inferred` compares function names and parameter types with the rule file (`sep41-v0.5.2` here). It does not run the code. A contract can match every signature and still charge hidden fees, freeze balances, or report a balance it does not hold. `protocol` says only that the contract is a Stellar Asset Contract. The asset's issuer still controls its flags, such as authorization and clawback. Simulate every transaction before you sign it, and show the tier next to each token rather than hiding it.

## 2. An explorer showing a contract's tiers and history

An explorer page for one contract should show each tier on its own, because each one answers a different question. `token-partial` (`CD3E7…`) declares SEP-41, but its code has 8 of the 10 functions:

<!-- tutorial: offline -->
```text
$ sep47idx contract --network testnet --db cookbook.db CD3E7OWS75YZH7LPHI3ELBX5WOYV2H4J5XQJKLAR57JZMPZAGY7JKGC5 | sed -n '1,2p;/^SEP-41/,+1p'
CD3E7OWS75YZH7LPHI3ELBX5WOYV2H4J5XQJKLAR57JZMPZAGY7JKGC5 (testnet, wasm), archived=false, as of ledger 10
Wasm: 2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880
SEP-41: declared=true, inferred=partial (sep41-v0.5.2), verified=not run, protocol=false
  Missing: burn, burn_from
```

Over HTTP, `GET /v1/contracts/{id}` returns every claim with its four tiers, and the version history. Here it is narrowed to the SEP-41 claim:

<!-- tutorial: offline -->
```text
$ curl -s http://127.0.0.1:18080/v1/contracts/CD3E7OWS75YZH7LPHI3ELBX5WOYV2H4J5XQJKLAR57JZMPZAGY7JKGC5 | python3 -c 'import json, sys; d = json.load(sys.stdin); d["claims"] = [c for c in d["claims"] if c["sep"] == 41]; print(json.dumps(d, indent=4))'
{
    "contract_id": "CD3E7OWS75YZH7LPHI3ELBX5WOYV2H4J5XQJKLAR57JZMPZAGY7JKGC5",
    "network": "testnet",
    "kind": "wasm",
    "wasm_hash": "2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880",
    "exec_ref": null,
    "archived": false,
    "claims": [
        {
            "sep": 41,
            "declared": true,
            "inferred": {
                "status": "partial",
                "ruleset_version": "sep41-v0.5.2",
                "missing": [
                    "burn",
                    "burn_from"
                ],
                "mismatched": [],
                "matched_version": null
            },
            "verified": null,
            "protocol": false,
            "source": "sep47-meta",
            "anomaly": null
        }
    ],
    "history": [
        {
            "wasm_hash": "2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880",
            "from_ledger": 2,
            "to_ledger": null,
            "exec_ref": null
        }
    ],
    "parser_version": "1",
    "as_of_ledger": 10
}
```

`GET /v1/contracts/{id}/history` pages through every version, with the claims each version had. Recipe 4 shows a contract with more than one version.

```go
d, err := c.GetContract(ctx, id)
if err != nil {
	log.Fatal(err)
}
for _, cl := range d.Claims {
	if cl.SEP != 41 {
		continue
	}
	inferred := "none"
	if cl.Inferred != nil {
		inferred = cl.Inferred.Status + " (" + cl.Inferred.RulesetVersion + ")"
	}
	verified := "not run"
	if cl.Verified != nil {
		verified = cl.Verified.Verdict
		if cl.Verified.Stale {
			verified += ", stale"
		}
	}
	fmt.Printf("SEP-41 declared=%t inferred=%s verified=%s protocol=%t\n", cl.Declared, inferred, verified, cl.Protocol)
}

it := c.HistoryIterator(ctx, id, 50)
for it.Next() {
	for _, v := range it.History() {
		to := "current"
		if v.ToLedger != nil {
			to = fmt.Sprint(*v.ToLedger)
		}
		hash := "unresolved"
		if v.WasmHash != nil {
			hash = *v.WasmHash
		}
		fmt.Printf("ledger %d..%s %s\n", v.FromLedger, to, hash)
	}
}
if err := it.Err(); err != nil {
	log.Fatal(err)
}
```

```text
SEP-41 declared=true inferred=partial (sep41-v0.5.2) verified=not run protocol=false
ledger 2..current 2cf19ac29ba8a9f53eda71c1b15a322d7704db28ed8d98d9e77ea8ce22fa5880
```

**What this does not prove.** Never merge the tiers into one badge. `declared` is what the contract's meta says, and nothing checks it. `inferred` is a signature comparison, as in recipe 1. `verified` is `null` until an operator runs the test suite on testnet. When it is set, a `pass` means the suite's checks passed on that exact Wasm hash; it is not a security audit. After an upgrade, `stale` is `true` and the result no longer counts. Show `as_of_ledger`, so a reader knows how current the page is.

## 3. A researcher exporting the undeclared gap

The undeclared gap is the set of contracts whose interface matches a SEP while their code declares no SEP at all. Its size shows how far SEP-47 adoption lags behind real use. The CLI prints it directly:

<!-- tutorial: offline -->
```text
$ sep47idx gap --network testnet --db cookbook.db --sep 41 --json
{
  "sep": 41,
  "tier": "inferred",
  "ruleset_version": "sep41-v0.5.2",
  "parser_version": "1",
  "count": 2,
  "contracts": [
    {
      "contract_id": "CCL6VLWVAD4LCB6KIRXFDTKDE7L5LEAVGBB7ALEDYT3HUHELZYTIEYCS",
      "wasm_hash": "b9dee7a76d341dcbc318157673752274f908e290e41735ba8c1305a522e5bcc5",
      "ok_count": 10
    },
    {
      "contract_id": "CD6Z6DVYT3D5IU55JHPHVPKIBONSCF544G4ZE4PUJ2VESGS4UOYABS3T",
      "wasm_hash": "b9dee7a76d341dcbc318157673752274f908e290e41735ba8c1305a522e5bcc5",
      "ok_count": 10
    }
  ]
}
```

Both contracts run the same Wasm, so the gap is 2 contracts but 1 hash. A factory can deploy one Wasm many times, so report both counts. `GET /v1/stats` has the totals. Its `adoption` counters use the Go field names, such as `GapContracts`:

<!-- tutorial: offline -->
```text
$ curl -s http://127.0.0.1:18080/v1/stats | python3 -c 'import json, sys; a = json.load(sys.stdin)["adoption"]; print(a["GapContracts"], "contracts,", a["GapUsedHashes"], "hashes")'
2 contracts, 1 hashes
```

The API has no gap list. The Go client builds one: take the contracts whose SEP-41 interface matches, and keep those that declare nothing:

```go
fmt.Println("contract_id,wasm_hash")
it := c.ContractsIterator(ctx, client.ContractsFilter{Implements: []int{41}, Tier: "inferred"})
for it.Next() {
	for _, k := range it.Contracts() {
		d, err := c.GetContract(ctx, k.ID)
		if err != nil {
			log.Fatal(err)
		}
		declares := false
		for _, cl := range d.Claims {
			declares = declares || cl.Declared
		}
		if !declares && d.WasmHash != nil {
			fmt.Printf("%s,%s\n", d.ContractID, *d.WasmHash)
		}
	}
}
if err := it.Err(); err != nil {
	log.Fatal(err)
}
```

```text
contract_id,wasm_hash
CCL6VLWVAD4LCB6KIRXFDTKDE7L5LEAVGBB7ALEDYT3HUHELZYTIEYCS,b9dee7a76d341dcbc318157673752274f908e290e41735ba8c1305a522e5bcc5
CD6Z6DVYT3D5IU55JHPHVPKIBONSCF544G4ZE4PUJ2VESGS4UOYABS3T,b9dee7a76d341dcbc318157673752274f908e290e41735ba8c1305a522e5bcc5
```

It lists the same two contracts as `sep47idx gap`. It makes one request per matching contract, so on a large index prefer the CLI on a copy of the database.

**What this does not prove.** The gap is always labelled `inferred`. A matching interface does not show that the authors meant to implement SEP-41, or that the code behaves as SEP-41 says. Report it as "has the SEP-41 interface and declares nothing", not as "is a SEP-41 token". Record `ruleset_version` with any export, since a new rule file can change who is in the gap.

## 4. A monitor watching upgrades

An upgrade replaces a contract's code while its ID stays the same. Anything learned about the old code, including a verified result, stops applying. A monitor follows `GET /v1/events/upgrades`, a Server-Sent Events stream with one event per new contract version.

The fixture network has no upgrades, so this recipe uses public testnet. Contract `CCY2CAOH…` was upgraded twice within two ledgers. Indexing ledgers 6274090 to 6274110 (captured on 20 December 2026, against the default testnet RPC) records both upgrades:

```text
$ sep47idx sync --network testnet --db upgrades.db --start-ledger 6274090 --stop-ledger 6274110
$ sep47idx stats --network testnet --db upgrades.db | head -2
testnet: last indexed ledger 6274110; 31 stored contracts, 1 archived
Live: 30 Wasm, 0 Wasm references (0 unresolved), 0 SAC (protocol)
$ sep47idx contract --network testnet --db upgrades.db --history CCY2CAOHGLUXH75DB2LYF2FGYOBNO6LCECGRPCEMYPJZ5XZJ72UM3G4D | grep -E "^[0-9]|SEP-41"
6274092..6274098  17946cea4aa903fed859280613255e75ed7dfe548f452e6dc6303ef701f3fff6
SEP-41: declared=false, inferred=mismatch (sep41-v0.5.2), verified=not run, protocol=false
6274098..6274099  7350268ae4e9da429992a0cb2e20dd87bf072cdaf8eed4154d983f6d550a1879
SEP-41: declared=false, inferred=mismatch (sep41-v0.5.2), verified=not run, protocol=false
6274099..current  17946cea4aa903fed859280613255e75ed7dfe548f452e6dc6303ef701f3fff6
SEP-41: declared=false, inferred=mismatch (sep41-v0.5.2), verified=not run, protocol=false
```

`sync` prints nothing to standard output when it stops at `--stop-ledger`; its progress is logged as JSON on standard error. The contract was created at ledger 6274092, moved to Wasm `7350…` at 6274098, and went back to `1794…` one ledger later.

Serve the index and read the stream from ledger 6274098. Each event's `id` is its ledger, so a client that reconnects with `Last-Event-ID` (or `?since=`) resumes after the last event it saw. The server checks for new versions every 5 seconds:

```text
$ sep47idx serve --network testnet --db upgrades.db --addr 127.0.0.1:18081 > serve.log 2>&1 &
$ curl -sN --max-time 10 'http://127.0.0.1:18081/v1/events/upgrades?since=6274098' | head -5
retry: 5000

id: 6274099
data: {"contract_id":"CCY2CAOHGLUXH75DB2LYF2FGYOBNO6LCECGRPCEMYPJZ5XZJ72UM3G4D","previous_wasm_hash":"7350268ae4e9da429992a0cb2e20dd87bf072cdaf8eed4154d983f6d550a1879","new_wasm_hash":"17946cea4aa903fed859280613255e75ed7dfe548f452e6dc6303ef701f3fff6","ledger":6274099,"kind":"wasm","exec_ref":null}

```

The stream also carries the first version the index saw of each contract, with `previous_wasm_hash` set to `null`. These come from new deployments, and from contracts first seen in the synced range. A monitor that wants only upgrades skips them:

```go
c := client.NewClient("http://127.0.0.1:18081")
errSeen := errors.New("seen one upgrade")
err := c.UpgradesStream(ctx, 6274098, func(ch client.VersionChange) error {
	if ch.PreviousHash == nil || ch.NewHash == nil {
		return nil
	}
	fmt.Printf("ledger %d: %s upgraded %s -> %s\n", ch.Ledger, ch.ContractID, *ch.PreviousHash, *ch.NewHash)
	return errSeen
})
if err != nil && !errors.Is(err, errSeen) {
	log.Fatal(err)
}
```

```text
ledger 6274099: CCY2CAOHGLUXH75DB2LYF2FGYOBNO6LCECGRPCEMYPJZ5XZJ72UM3G4D upgraded 7350268ae4e9da429992a0cb2e20dd87bf072cdaf8eed4154d983f6d550a1879 -> 17946cea4aa903fed859280613255e75ed7dfe548f452e6dc6303ef701f3fff6
```

The example stops after the first upgrade. A real monitor keeps the handler running, stores the last ledger it handled, and passes it as `since` when it reconnects. In production, run `sep47idx sync --follow` next to `serve`, so the stream keeps advancing.

**What this does not prove.** An event says that the code hash changed at a ledger, and nothing about the new code. Read `GET /v1/wasm/{hash}` for the new hash to see its declared and inferred status. Treat any verified result for the old hash as stale. The stream covers only the ledgers this index has synced: check `lag` in `GET /v1/health` before you rely on the absence of an event. A version whose `wasm_hash` is `null` belongs to a `wasm_ref` contract whose executable reference is not resolved yet; it claims nothing.
