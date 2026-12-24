package sync

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/Soroban-CII/soroindex/internal/ingest"
	"github.com/Soroban-CII/soroindex/internal/store"
)

// chunkSource serves latest ledgers in batches of size, records every fetch
// and how many ran at once, and can block a fetch until released.
type chunkSource struct {
	latest, size uint32

	mu         sync.Mutex
	fetches    []uint32
	running    int
	maxRunning int
	started    chan uint32 // receives the first ledger of each fetch when set
	gate       chan struct{}
}

func (s *chunkSource) Window(context.Context) (ingest.Window, error) {
	return ingest.Window{Oldest: 1, Latest: s.latest}, nil
}

func (s *chunkSource) Fetch(ctx context.Context, from uint32) (ingest.Batch, error) {
	s.mu.Lock()
	s.fetches = append(s.fetches, from)
	s.running++
	if s.running > s.maxRunning {
		s.maxRunning = s.running
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running--
		s.mu.Unlock()
	}()
	if s.started != nil {
		select {
		case s.started <- from:
		case <-ctx.Done():
			return ingest.Batch{}, ctx.Err()
		}
	}
	if s.gate != nil {
		select {
		case <-s.gate:
		case <-ctx.Done():
			return ingest.Batch{}, ctx.Err()
		}
	}
	to := min(from+s.size-1, s.latest)
	b := ingest.Batch{From: from, To: to, Latest: s.latest}
	for n := from; n <= to; n++ {
		b.Facts = append(b.Facts, ingest.ContractFacts{Ledger: n})
	}
	return b, nil
}

func lastLedgerOf(t *testing.T, s *store.Store) uint32 {
	t.Helper()
	v, err := s.State(context.Background(), store.KeyLastLedger)
	if errors.Is(err, store.ErrNotFound) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.ParseUint(v, 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	return uint32(n)
}

// TestNextBatchIsFetchedWhileTheCurrentOneCommits blocks the commit of batch
// 1..3 until the fetch of 4..6 has started. Without the overlap the commit
// would wait forever and the test would time out.
func TestNextBatchIsFetchedWhileTheCurrentOneCommits(t *testing.T) {
	src := &chunkSource{latest: 9, size: 3, started: make(chan uint32, 8)}
	// The first fetch's start signal is consumed here; later ones by Apply.
	applied := 0
	apply := func(ctx context.Context, tx *store.Tx, f ingest.ContractFacts) error {
		if f.Ledger == 1 {
			// Inside the commit of the first batch: wait for the next fetch to start.
			for {
				select {
				case from := <-src.started:
					if from == 4 {
						applied++
						return writeFact(ctx, tx, f)
					}
				case <-time.After(5 * time.Second):
					return errors.New("the next batch was not being fetched during the commit")
				}
			}
		}
		return writeFact(ctx, tx, f)
	}
	s := testStore(t)
	l := Loop{Store: s, Source: src, StartLedger: 1, Apply: apply}
	if err := l.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if applied != 1 {
		t.Fatalf("overlap observed %d times, want 1", applied)
	}
	if got := lastLedgerOf(t, s); got != 9 {
		t.Fatalf("last_ledger = %d, want 9", got)
	}
	src.mu.Lock()
	defer src.mu.Unlock()
	if want := []uint32{1, 4, 7}; len(src.fetches) != len(want) || src.fetches[0] != 1 || src.fetches[1] != 4 || src.fetches[2] != 7 {
		t.Fatalf("fetches = %v, want %v: each batch is fetched once", src.fetches, want)
	}
}

// TestAtMostOneBatchIsInFlight shows no more than one fetch runs at a time,
// so memory stays bounded to the batch committing plus one fetched ahead.
func TestAtMostOneBatchIsInFlight(t *testing.T) {
	src := &chunkSource{latest: 40, size: 4}
	l := Loop{Store: testStore(t), Source: src, StartLedger: 1, Apply: writeFact}
	if err := l.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if src.maxRunning != 1 {
		t.Fatalf("max concurrent fetches = %d, want 1", src.maxRunning)
	}
	if len(src.fetches) != 10 {
		t.Fatalf("fetches = %v, want 10 batches", src.fetches)
	}
}

// TestCancelDiscardsTheBatchFetchedAhead cancels the run during a commit
// while the next fetch is blocked. Run must return, leave last_ledger at the
// previous batch and never write the batch that was being fetched.
func TestCancelDiscardsTheBatchFetchedAhead(t *testing.T) {
	src := &chunkSource{latest: 9, size: 3, started: make(chan uint32, 8)}
	src.gate = make(chan struct{}) // the fetch of 4..6 never completes by itself
	s := testStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Release the first fetch only: the gate is closed after it is read.
	go func() { src.gate <- struct{}{} }()
	apply := func(ctx context.Context, tx *store.Tx, f ingest.ContractFacts) error {
		if f.Ledger == 1 {
			// The first fetch's own start signal, then the one ahead.
			<-src.started
			select {
			case from := <-src.started:
				if from != 4 {
					return errors.New("unexpected fetch")
				}
			case <-time.After(5 * time.Second):
				return errors.New("the next batch was not being fetched during the commit")
			}
			cancel()
		}
		return writeFact(ctx, tx, f)
	}
	l := Loop{Store: s, Source: src, StartLedger: 1, Apply: apply}
	done := make(chan error, 1)
	go func() { done <- l.Run(ctx) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Run returned nil after a cancel")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after the cancel; the fetch ahead was not stopped")
	}
	if got := lastLedgerOf(t, s); got != 0 {
		t.Fatalf("last_ledger = %d after a cancelled first commit, want 0", got)
	}
	src.mu.Lock()
	defer src.mu.Unlock()
	if src.running != 0 {
		t.Fatalf("%d fetches still running after Run returned", src.running)
	}
}

// TestNoOverlapFetchesOneBatchAtATime keeps the old behaviour available and
// reaches the same final state: no fetch is running while a batch commits.
func TestNoOverlapFetchesOneBatchAtATime(t *testing.T) {
	src := &chunkSource{latest: 12, size: 4}
	s := testStore(t)
	l := Loop{Store: s, Source: src, StartLedger: 1, NoOverlap: true,
		Apply: func(ctx context.Context, tx *store.Tx, f ingest.ContractFacts) error {
			src.mu.Lock()
			running := src.running
			src.mu.Unlock()
			if running != 0 {
				return errors.New("a fetch was running during the commit")
			}
			return writeFact(ctx, tx, f)
		}}
	if err := l.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := lastLedgerOf(t, s); got != 12 {
		t.Fatalf("last_ledger = %d, want 12", got)
	}
}
