package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/fakerpc"
	"github.com/Soroban-CII/soroindex/internal/store"
)

// scenarioDir holds the scripted RPC failures. docs/troubleshooting.md
// links each one as a reproducible example, so they are tested here
// exactly as documented.
const scenarioDir = "../../scripts/fakerpc/scenarios"

// TestSyncScenarios runs the sync command against every fakerpc scenario,
// served over real HTTP, and checks the exit status, the --json error, the
// state left in the database and that failures reached the server as
// often as retries require. Each scenario file states what it expects.
func TestSyncScenarios(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(scenarioDir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 6 {
		t.Fatalf("found %d scenarios in %s, want at least six", len(files), scenarioDir)
	}
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".json")
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(file) // #nosec G304 -- fixed test directory
			if err != nil {
				t.Fatal(err)
			}
			sc, err := fakerpc.Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			fake := fakerpc.New(sc)
			srv := httptest.NewServer(fake)
			t.Cleanup(srv.Close)

			db := filepath.Join(t.TempDir(), "testnet.db")
			args := append([]string{"sync", "--json", "--network", "testnet", "--db", db, "--rpc-url", srv.URL}, sc.SyncArgs...)
			var out, errb bytes.Buffer
			code := run(args, &out, &errb)
			log := errb.String()
			want := sc.Expect

			if code != want.Exit {
				t.Fatalf("sync exit = %d, want %d\nstderr:\n%s", code, want.Exit, log)
			}
			if want.Exit != 0 {
				gotCode, gotMsg := jsonError(t, log)
				if want.ErrorCode != "" && gotCode != want.ErrorCode {
					t.Errorf("error code = %q, want %q (message %q)", gotCode, want.ErrorCode, gotMsg)
				}
				if !strings.Contains(gotMsg, want.ErrorContains) {
					t.Errorf("error message = %q, want it to contain %q", gotMsg, want.ErrorContains)
				}
			}
			for _, frag := range want.LogContains {
				if !strings.Contains(log, frag) {
					t.Errorf("sync log does not contain %s\nstderr:\n%s", frag, log)
				}
			}
			for method, n := range want.MinCalls {
				if got := fake.Calls(method); got < n {
					t.Errorf("%s calls = %d, want at least %d", method, got, n)
				}
			}

			if want.NoDatabase {
				if _, err := os.Stat(db); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("sync created %s (stat err %v); it must stop before opening the database", db, err)
				}
				return
			}
			st, err := store.Open(context.Background(), db, store.Options{Passphrase: config.Testnet.Passphrase, ReadOnly: true})
			if err != nil {
				t.Fatalf("open the database sync left: %v", err)
			}
			t.Cleanup(func() { _ = st.Close() }) // read-only
			assertStateUint(t, st, store.KeyLastLedger, want.LastLedger)
			assertStateUint(t, st, store.KeyLastProtocol, want.LastProtocol)
		})
	}
}

// jsonError returns the code and message of the --json error line sync
// wrote to stderr, among its JSON log lines.
func jsonError(t *testing.T, stderr string) (code, message string) {
	t.Helper()
	sc := bufio.NewScanner(strings.NewReader(stderr))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		var body errorBody
		if json.Unmarshal(sc.Bytes(), &body) == nil && body.Error.Code != "" {
			return body.Error.Code, body.Error.Message
		}
	}
	t.Fatalf("no --json error object on stderr:\n%s", stderr)
	return "", ""
}

// assertStateUint checks one sync_state key: want nil means the key must
// be absent, so a failed run is shown to have written nothing.
func assertStateUint(t *testing.T, st *store.Store, key string, want *uint32) {
	t.Helper()
	got, err := st.State(context.Background(), key)
	if want == nil {
		if !errors.Is(err, store.ErrNotFound) {
			t.Errorf("%s = %q (err %v), want it unset", key, got, err)
		}
		return
	}
	if err != nil {
		t.Errorf("%s: %v, want %d", key, err, *want)
		return
	}
	if got != strconv.FormatUint(uint64(*want), 10) {
		t.Errorf("%s = %s, want %d", key, got, *want)
	}
}
