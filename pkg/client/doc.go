// Package client provides a typed Go client for the sep47idx /v1 HTTP API.
//
// # Basic usage
//
//	c := client.NewClient("http://localhost:8080")
//
//	// List all contracts declaring SEP-41.
//	page, err := c.Contracts(ctx, client.ContractsFilter{
//	    Implements: []int{41},
//	    Tier:       "declared",
//	})
//	for _, contract := range page.Contracts {
//	    fmt.Println(contract.ID, contract.Kind)
//	}
//
// # Pagination iterators
//
// Every listing endpoint has a matching iterator that follows cursors
// automatically and stops on context cancellation.
//
//	it := c.ContractsIterator(ctx, client.ContractsFilter{Tier: "inferred"})
//	for it.Next() {
//	    for _, contract := range it.Contracts() {
//	        fmt.Println(contract.ID)
//	    }
//	}
//	if err := it.Err(); err != nil {
//	    log.Fatal(err)
//	}
//
// # Retry-After-aware retries (issue #290)
//
// By default the client retries 429 and 5xx responses up to 4 times with
// exponential backoff.  When the server returns a Retry-After or
// RateLimit-Reset header the client waits exactly that long instead of
// computing its own delay.
//
//	// Use custom retry settings.
//	c := client.NewClient("http://localhost:8080",
//	    client.WithRetry(client.RetryConfig{
//	        MaxAttempts: 5,
//	        BaseDelay:   time.Second,
//	        MaxDelay:    60 * time.Second,
//	    }),
//	)
//
//	// Disable retries entirely.
//	c := client.NewClient("http://localhost:8080",
//	    client.WithRetry(client.RetryConfig{MaxAttempts: 1}),
//	)
//
// # Other operations
//
//	// Get a single contract detail.
//	detail, err := c.GetContract(ctx, "CAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAK")
//
//	// Stream contract upgrades via SSE.
//	err = c.UpgradesStream(ctx, 0, func(change client.VersionChange) error {
//	    fmt.Printf("Contract %s upgraded at ledger %d\n", change.ContractID, change.Ledger)
//	    return nil
//	})
package client
