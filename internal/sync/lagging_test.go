package sync

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Soroban-CII/soroindex/internal/ingest"
	"github.com/Soroban-CII/soroindex/internal/store"
)

// laggingSource wraps source and answers some Window or Fetch calls the way
// ingest.LedgerSource does when a load-balanced RPC routes the call to a
// node behind the tip: an error marked ingest.ErrLedgerOutOfRange.
type laggingSource struct {
	source
	windowFails int // the first windowFails Window calls fail
	fetchFails  int // the first fetchFails Fetch calls fail; -1 means every call
	fetches     int
	// gapAfter, when set, makes every Window after the first failed Fetch
	// report a retention window that starts past the resume point.
	gapAfter bool
	failed   bool
}

func lagErr(from uint32) error {
	return fmt.Errorf("getLedgers from %d: %w: rpc error -32600: behind", from, ingest.ErrLedgerOutOfRange)
}

func (s *laggingSource) Window(ctx context.Context) (ingest.Window, error) {
	if s.windowFails > 0 {
		s.windowFails--
		return ingest.Window{}, fmt.Errorf("probe retention window: %w", lagErr(s.latest))
	}
	if s.gapAfter && s.failed {
		return ingest.Window{Oldest: s.latest, Latest: s.latest}, nil
	}
	return s.source.Window(ctx)
}

func (s *laggingSource) Fetch(ctx context.Context, from uint32) (ingest.Batch, error) {
	s.fetches++
	if s.fetchFails < 0 || s.fetches <= s.fetchFails {
		s.failed = true
		return ingest.Batch{}, lagErr(from)
	}
	return s.source.Fetch(ctx, from)
}

func lastLedger(t *testing.T, s *store.Store) string {
	t.Helper()
	v, err := s.State(context.Background(), store.KeyLastLedger)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestLaggingNodeFetchIsRecheckedNotFatal(t *testing.T) {
	s := testStore(t)
	src := &laggingSource{source: source{oldest: 1, latest: 12}, fetchFails: 2}
	l := Loop{Store: s, Source: src, StartLedger: 10, Apply: writeFact, LagRetryWait: time.Millisecond}
	if err := l.Run(context.Background()); err != nil {
		t.Fatalf("a node one ledger behind stopped sync: %v", err)
	}
	if got := lastLedger(t, s); got != "12" {
		t.Fatalf("last_ledger = %s, want 12", got)
	}
	if src.fetches != 3 {
		t.Fatalf("fetches = %d, want 2 rejected + 1 served", src.fetches)
	}
	// One window before each fetch, plus the caught-up recheck.
	if src.windows != 4 {
		t.Fatalf("windows = %d, want the window rechecked before every retry (4)", src.windows)
	}
}

func TestLaggingNodeWindowProbeIsRecheckedNotFatal(t *testing.T) {
	s := testStore(t)
	src := &laggingSource{source: source{oldest: 1, latest: 12}, windowFails: 1}
	l := Loop{Store: s, Source: src, StartLedger: 10, Apply: writeFact, LagRetryWait: time.Millisecond}
	if err := l.Run(context.Background()); err != nil {
		t.Fatalf("a lagging window probe stopped sync: %v", err)
	}
	if got := lastLedger(t, s); got != "12" {
		t.Fatalf("last_ledger = %s, want 12", got)
	}
}

func TestLaggingNodeGivesUpAfterRetriesAndWritesNothing(t *testing.T) {
	s := testStore(t)
	if err := s.SetState(context.Background(), store.KeyLastLedger, "9"); err != nil {
		t.Fatal(err)
	}
	src := &laggingSource{source: source{oldest: 1, latest: 12}, fetchFails: -1}
	l := Loop{Store: s, Source: src, Apply: func(context.Context, *store.Tx, ingest.ContractFacts) error {
		t.Fatal("apply called without a fetched batch")
		return nil
	}, LagRetries: 3, LagRetryWait: time.Millisecond}
	err := l.Run(context.Background())
	if !errors.Is(err, ingest.ErrLedgerOutOfRange) {
		t.Fatalf("err = %v, want ErrLedgerOutOfRange once retries are spent", err)
	}
	if src.fetches != 4 {
		t.Fatalf("fetches = %d, want 1 + 3 retries", src.fetches)
	}
	if got := lastLedger(t, s); got != "9" {
		t.Fatalf("last_ledger = %s, want 9 (unchanged)", got)
	}
}

func TestLaggingNodeStillReportsARealRetentionGap(t *testing.T) {
	s := testStore(t)
	if err := s.SetState(context.Background(), store.KeyLastLedger, "9"); err != nil {
		t.Fatal(err)
	}
	src := &laggingSource{source: source{oldest: 1, latest: 12}, fetchFails: -1, gapAfter: true}
	l := Loop{Store: s, Source: src, Apply: writeFact, LagRetryWait: time.Millisecond}
	if err := l.Run(context.Background()); !errors.Is(err, ErrRetentionGap) {
		t.Fatalf("err = %v, want ErrRetentionGap from the recheck", err)
	}
	if src.fetches != 1 {
		t.Fatalf("fetches = %d, want 1: the recheck must stop before fetching across the gap", src.fetches)
	}
	if got := lastLedger(t, s); got != "9" {
		t.Fatalf("last_ledger = %s, want 9 (unchanged)", got)
	}
}

func TestOtherFetchErrorsAreNotRetried(t *testing.T) {
	s := testStore(t)
	boom := errors.New("boom")
	src := &errSource{source: source{oldest: 1, latest: 12}, err: boom}
	l := Loop{Store: s, Source: src, StartLedger: 10, Apply: writeFact, LagRetryWait: time.Millisecond}
	if err := l.Run(context.Background()); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	if src.fetches != 1 {
		t.Fatalf("fetches = %d, want 1: only out-of-range answers are rechecked", src.fetches)
	}
}

func TestLaggingNodeWaitHonoursCancellation(t *testing.T) {
	s := testStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	src := &laggingSource{source: source{oldest: 1, latest: 12}, fetchFails: -1}
	l := Loop{Store: s, Source: src, StartLedger: 10, Apply: writeFact, LagRetryWait: time.Hour}
	done := make(chan error, 1)
	go func() { done <- l.Run(ctx) }()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run kept waiting after its context was cancelled")
	}
}

type errSource struct {
	source
	err     error
	fetches int
}

func (s *errSource) Fetch(context.Context, uint32) (ingest.Batch, error) {
	s.fetches++
	return ingest.Batch{}, s.err
}
