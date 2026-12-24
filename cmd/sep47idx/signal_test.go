//go:build !windows

package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/store"
)

// lockedBuffer lets the test read a child's stderr while the child writes it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestSignalHelperProcess is not a test: the subprocess tests below re-run the
// test binary with SEP47IDX_HELPER_ARGS set so that run() executes in its own
// process and can receive a real signal.
func TestSignalHelperProcess(t *testing.T) {
	raw := os.Getenv("SEP47IDX_HELPER_ARGS")
	if raw == "" {
		t.Skip("helper process only")
	}
	os.Exit(run(strings.Split(raw, "\x1f"), os.Stdout, os.Stderr))
}

func TestSyncStopsCleanlyOnSIGTERM(t *testing.T) {
	server := syncRPC(t, 1)
	db := filepath.Join(t.TempDir(), "testnet.db")
	args := []string{"sync", "--db", db, "--rpc-url", server.URL, "--start-ledger", "10", "--follow", "--interval", "1h"}

	cmd := exec.Command(os.Args[0], "-test.run=^TestSignalHelperProcess$") // #nosec G204 G702 -- re-executes this test binary
	cmd.Env = append(os.Environ(), "SEP47IDX_HELPER_ARGS="+strings.Join(args, "\x1f"))
	stderr := &lockedBuffer{}
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	// Wait until the first batch is committed and sync is idle at the tip.
	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(stderr.String(), `"caught_up":true`) {
		select {
		case err := <-done:
			t.Fatalf("sync exited before SIGTERM: %v\n%s", err, stderr.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("sync never caught up:\n%s", stderr.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("SIGTERM did not end sync cleanly: %v\n%s", err, stderr.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("sync ignored SIGTERM:\n%s", stderr.String())
	}
	if !strings.Contains(stderr.String(), "sync stopped by signal") {
		t.Fatalf("missing stop record:\n%s", stderr.String())
	}

	s, err := store.Open(context.Background(), db, store.Options{Passphrase: config.Testnet.Passphrase, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if last, err := s.State(context.Background(), store.KeyLastLedger); err != nil || last != "10" {
		t.Fatalf("last_ledger %q after SIGTERM: %v", last, err)
	}
}
