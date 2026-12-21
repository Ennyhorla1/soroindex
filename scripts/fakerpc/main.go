// Command fakerpc serves a scripted Stellar RPC node for offline tests and
// for reproducing sync failures by hand. Without -scenario it serves
// testnet ledgers 1..10 with no faults, as the integration workflow's
// compose-offline job expects. With -scenario it serves one of the files
// in scripts/fakerpc/scenarios (format: scripts/fakerpc/README.md):
//
//	go run ./scripts/fakerpc -addr :8545 -scenario scripts/fakerpc/scenarios/rate-limited.json
package main

import (
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Soroban-CII/soroindex/internal/fakerpc"
)

func main() {
	addr := flag.String("addr", ":8545", "listen address")
	scenarioPath := flag.String("scenario", "", "scenario file to serve; empty serves testnet ledgers 1..10 with no faults")
	flag.Parse()

	scenario := fakerpc.Default()
	if *scenarioPath != "" {
		b, err := os.ReadFile(*scenarioPath) // #nosec G304 -- operator-supplied scenario path
		if err != nil {
			log.Fatal(err)
		}
		if scenario, err = fakerpc.Parse(b); err != nil {
			log.Fatalf("%s: %v", *scenarioPath, err)
		}
	}

	// Listening before logging lets -addr name port 0: the log line then
	// carries the port the system chose, which is how the kill-resume test
	// finds a fake it started.
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("fakerpc listening on %s: %s", ln.Addr(), scenario.Description)
	if len(scenario.SyncArgs) > 0 {
		log.Printf("reproduce with: sep47idx sync --network testnet --db <file> --rpc-url http://<addr> %s", strings.Join(scenario.SyncArgs, " "))
	}
	srv := &http.Server{
		Handler:           fakerpc.New(scenario),
		ReadHeaderTimeout: 5 * time.Second,
	}
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}
