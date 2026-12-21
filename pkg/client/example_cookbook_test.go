package client_test

// The pkg/client half of each recipe in docs/cookbook.md. They compile with
// every `go test` run. They have no Output comment because they need a
// running server: docs/cookbook.md shows what each printed against the
// server the cookbook starts.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/Soroban-CII/soroindex/pkg/client"
)

// Example_walletTokens lists the contracts a wallet can offer as SEP-41
// tokens: those whose interface matches SEP-41 (inferred) and Stellar Asset
// Contracts (protocol). A declaration alone is a claim, so the declared tier
// is not used.
func Example_walletTokens() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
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
}

// Example_explorerTiersAndHistory prints each tier of one contract's SEP-41
// claim separately, then every code version it has run.
func Example_explorerTiersAndHistory() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := client.NewClient("http://127.0.0.1:18080")
	const id = "CD3E7OWS75YZH7LPHI3ELBX5WOYV2H4J5XQJKLAR57JZMPZAGY7JKGC5"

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
}

// Example_undeclaredGap rebuilds `sep47idx gap --sep 41` over the API:
// contracts whose interface matches SEP-41 and that declare no SEP at all.
func Example_undeclaredGap() {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c := client.NewClient("http://127.0.0.1:18080")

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
}

// Example_monitorUpgrades follows the upgrade stream from a ledger and
// reports the first event that replaced code. An event whose previous hash
// is null is the first version the index saw of that contract, not an
// upgrade, so it is skipped.
func Example_monitorUpgrades() {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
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
}
