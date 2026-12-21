package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/Soroban-CII/soroindex/internal/clierr"
	"github.com/Soroban-CII/soroindex/pkg/client"
)

func init() {
	commands["watch"] = command{
		summary: "Watch contract upgrades from a running server",
		run:     runWatch,
	}
}

func runWatch(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(stderr)

	serverURL := fs.String("server", "http://127.0.0.1:8080", "Server URL")
	network := fs.String("network", "", "Network name")
	jsonOutput := fs.Bool("json", false, "Output events as JSON")
	var contracts stringSlice
	fs.Var(&contracts, "contract", "Filter by contract ID (repeatable)")

	if err := fs.Parse(args); err != nil {
		return exitError
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigChan
		cancel()
	}()

	opts := []client.Option{}
	if *network != "" {
		opts = append(opts, client.WithNetwork(*network))
	}
	c := client.NewClient(*serverURL, opts...)

	watchOpts := client.WatchUpgradesOptions{
		Contracts: contracts,
	}

	err := c.WatchUpgrades(ctx, watchOpts, func(change client.VersionChange) error {
		if *jsonOutput {
			b, err := json.Marshal(change)
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintln(stdout, string(b))
		} else {
			_, _ = fmt.Fprintf(stdout, "Upgrade: contract=%s ledger=%d from=%s to=%s\n", change.ContractID, change.Ledger, change.FromHash, change.ToHash)
			if len(change.Claims) > 0 {
				_, _ = fmt.Fprintln(stdout, "  Claims changes:")
				for _, cl := range change.Claims {
					_, _ = fmt.Fprintf(stdout, "    SEP-%d: %s -> %s\n", cl.SEP, cl.OldStatus, cl.NewStatus)
				}
			}
		}
		return nil
	})

	if err != nil && ctx.Err() == nil {
		errObj := clierr.Newf("bad_request", "%v", err)
		return fail(stderr, jsonRequested(args), "watch", errObj)
	}

	return exitOK
}

type stringSlice []string

func (s *stringSlice) String() string {
	return fmt.Sprintf("%v", []string(*s))
}

func (s *stringSlice) Set(value string) error {
	*s = append(*s, value)
	return nil
}
