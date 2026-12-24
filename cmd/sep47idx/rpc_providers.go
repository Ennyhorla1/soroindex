package main

import (
	"log/slog"

	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/ingest"
	"github.com/Soroban-CII/soroindex/internal/rpc"
)

// newRPC builds the RPC access sync, serve and phase0 share. One URL keeps
// the plain client, with its own retries. Several URLs build a failover pool:
// providers are tried in the order given, a provider that serves another
// network is dropped for good with a logged reason, and a provider that is
// only unreachable is retried on later calls.
func newRPC(cfg config.Common, log *slog.Logger) (ingest.RPC, error) {
	urls := cfg.RPCURLs()
	if len(urls) <= 1 {
		return rpc.New(rpc.Config{URL: cfg.RPCURL, Timeout: cfg.RPCTimeout, Concurrency: cfg.Concurrency, Logger: log, AuthHeaderName: cfg.RPCHeaderName, AuthHeaderValue: cfg.RPCHeaderValue})
	}
	return rpc.NewPool(rpc.PoolConfig{URLs: urls, Passphrase: cfg.Network.Passphrase, Timeout: cfg.RPCTimeout, Concurrency: cfg.Concurrency, Logger: log, AuthHeaderName: cfg.RPCHeaderName, AuthHeaderValue: cfg.RPCHeaderValue})
}
