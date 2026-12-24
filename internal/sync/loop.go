// Package sync advances an index through consecutive, final Stellar ledgers.
package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/Soroban-CII/soroindex/internal/ingest"
	"github.com/Soroban-CII/soroindex/internal/store"
)

// ErrRetentionGap means the resume point is older than the RPC's retained history.
var ErrRetentionGap = errors.New("resume point is outside RPC retention; seed or backfill the index")

// ErrNetworkReset means the RPC serves a different ledger history than the
// one this index was built from, under the same network passphrase: testnet
// (or futurenet) was reset. The index describes contracts that no longer
// exist, and continuing would mix two histories in one database, so sync
// refuses before writing anything. Start a new index in a new --db file.
var ErrNetworkReset = errors.New("network was reset: the RPC's ledger history no longer matches this index; start a new index with a new --db file")

// DefaultResetThreshold is how far, in ledgers, the stored last_ledger may
// be ahead of the RPC's latest ledger before sync calls it a reset. A
// lagging or failed-over node is a few ledgers behind; 17280 ledgers is
// about a day at 5 seconds per ledger, which no usable node is behind.
const DefaultResetThreshold = 17280

// DefaultLagRetries is how many times in a row Run waits and rechecks the
// window after the RPC rejects a ledger as out of its range
// (ingest.ErrLedgerOutOfRange) before it gives up. A node behind a load
// balancer that trails the tip by a ledger or two catches up within one or
// two ledger closes; five rechecks one second apart cover that.
const DefaultLagRetries = 5

// DefaultLagRetryWait is the pause before each of those rechecks.
const DefaultLagRetryWait = time.Second

// LedgerHasher is implemented by sources that can return the hash of one
// retained ledger. The loop uses it to compare the stored checkpoint with
// the node's history before writing; ingest.LedgerSource implements it.
type LedgerHasher interface {
	LedgerHash(ctx context.Context, seq uint32) (string, error)
}

// BatchMetrics summarises one committed batch. Fields are zeroed when
// caughtUp is true (no batch was processed in that Progress call).
//
// Units:
//   - Duration: wall-clock time from the first Source.Fetch call to the end
//     of the transaction commit, in nanoseconds (access via time.Duration).
//   - FactsProcessed: number of ledgers committed in this batch.
//   - RPCRetries: RPC retry events fired during the batch. Only populated
//     when Loop.RetryCounter is non-nil; excludes credentials and payloads.
type BatchMetrics struct {
	Duration       time.Duration
	FactsProcessed int
	RPCRetries     int64
}

// Source supplies consecutive ledger batches and fresh retention/tip observations.
type Source interface {
	Window(context.Context) (ingest.Window, error)
	Fetch(context.Context, uint32) (ingest.Batch, error)
}

// Loop commits facts and the resume point atomically, then follows the tip if requested.
type Loop struct {
	Store            *store.Store
	Source           Source
	Apply            func(context.Context, *store.Tx, ingest.ContractFacts) error
	RetryWasmFetches func(context.Context, *store.Tx) (int, int, error)
	StartLedger      uint32
	// StopLedger, when non-zero, causes Run to exit nil after committing this
	// ledger. It must not be less than StartLedger. A value of 0 means no limit.
	StopLedger uint32
	// StrictStop makes StopLedger an exact target (the --until-ledger flag): Run
	// rejects it together with Follow, and rejects a StopLedger below the stored
	// last_ledger instead of returning quietly, so a report built "to ledger N"
	// never silently contains more than N.
	StrictStop bool
	Follow     bool
	Interval   time.Duration
	// RetryCounter, if non-nil, is called once before and once after a batch
	// to populate BatchMetrics.RPCRetries. It must be safe for concurrent use.
	RetryCounter func() int64
	// VerifyBatch, when non-nil, is called with each fetched batch before it
	// commits. Return an error to halt the loop without writing anything.
	VerifyBatch func(ctx context.Context, b ingest.Batch) error
	// Progress runs after a batch commits or a fresh tip confirms caught_up.
	// m is zeroed when caughtUp is true (no batch was processed).
	Progress func(last, latest uint32, caughtUp bool, m BatchMetrics)
	// Prefetch, when set, runs after a batch is fetched and before its
	// transaction opens (Wasm fetch and analysis on a bounded pool). It
	// writes nothing; a cancelled prefetch leaves last_ledger unchanged.
	Prefetch func(context.Context, ingest.Batch) error
	// NoOverlap turns off fetching the next batch while the current one
	// commits. By default, once a batch has been fetched and verified, Run
	// starts fetching the one after it before the commit, so the RPC round
	// trip overlaps the SQLite transaction. Exactly one batch is ever in
	// flight ahead of the commit.
	NoOverlap bool
	// ResetThreshold overrides DefaultResetThreshold (ledgers).
	ResetThreshold uint32
	// LagRetries overrides DefaultLagRetries; LagRetryWait overrides
	// DefaultLagRetryWait. Tests shorten the wait.
	LagRetries   int
	LagRetryWait time.Duration
	// Log receives protocol-change records; nil discards them.
	Log *slog.Logger
}

// Run resumes stored progress; StartLedger is required only for an unseeded index.
// Retention is checked before any writes, including initialization of last_ledger.
func (l *Loop) Run(ctx context.Context) error {
	if l.Store == nil || l.Source == nil || l.Apply == nil {
		return errors.New("sync: store, source and apply are required")
	}
	if l.Interval < 0 {
		return errors.New("sync: interval must be positive")
	}
	// Validate stop before any network contact so the caller hears about it immediately.
	if l.StopLedger > 0 && l.StartLedger > 0 && l.StopLedger < l.StartLedger {
		return fmt.Errorf("sync: --stop-ledger %d is less than --start-ledger %d", l.StopLedger, l.StartLedger)
	}
	if l.StrictStop && l.Follow {
		return errors.New("sync: --until-ledger cannot be combined with --follow")
	}
	interval := l.Interval
	if interval == 0 {
		interval = 5 * time.Second
	}
	last, err := l.lastLedger(ctx)
	if err != nil {
		return err
	}
	if l.StrictStop && l.StopLedger > 0 && l.StopLedger < last {
		return fmt.Errorf("sync: --until-ledger %d is below the stored last_ledger %d", l.StopLedger, last)
	}
	// Already at or past the stop point (e.g. database was pre-seeded).
	if l.StopLedger > 0 && last >= l.StopLedger {
		return nil
	}
	checked := false // the hash checkpoint is compared once, before the first write
	// next is the batch being fetched while the previous one commits. Run
	// never returns with it running: it is awaited or cancelled first, and a
	// cancelled fetch is discarded, never written.
	var next *aheadFetch
	defer func() {
		if next != nil {
			next.discard()
		}
	}()
	protocol, haveProtocol, err := l.Store.LastProtocol(ctx)
	if err != nil {
		return err
	}
	lagging := 0 // consecutive out-of-range answers; reset by a fetched batch or a caught-up tip
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		w, err := l.Source.Window(ctx)
		if err != nil {
			if err := l.waitForLaggingNode(ctx, err, &lagging); err != nil {
				return err
			}
			continue
		}
		if w.Oldest == 0 || w.Oldest > w.Latest {
			return errors.New("sync: invalid retention window")
		}
		if last < w.Oldest-1 {
			return fmt.Errorf("%w: last %d, oldest %d", ErrRetentionGap, last, w.Oldest)
		}
		if last > w.Latest {
			if last-w.Latest > l.resetThreshold() {
				return fmt.Errorf("%w (stored last_ledger %d is %d ledgers ahead of the RPC's latest %d)", ErrNetworkReset, last, last-w.Latest, w.Latest)
			}
			return fmt.Errorf("sync: stored ledger %d exceeds RPC latest %d", last, w.Latest)
		}
		if !checked {
			if err := l.checkCheckpoint(ctx, w); err != nil {
				return err
			}
			checked = true
		}
		if last == w.Latest {
			lagging = 0
			if l.Progress != nil {
				l.Progress(last, w.Latest, true, BatchMetrics{})
			}
			if !l.Follow {
				return nil
			}
			timer := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
			continue
		}

		var retriesBefore int64
		if l.RetryCounter != nil {
			retriesBefore = l.RetryCounter()
		}
		fetchStart := time.Now()

		var b ingest.Batch
		if next != nil && next.from == last+1 {
			b, err = next.wait()
		} else {
			if next != nil {
				next.discard()
			}
			b, err = l.Source.Fetch(ctx, last+1)
		}
		next = nil
		if err != nil {
			// The window just put last+1 inside the node's range, so an
			// out-of-range answer means another node behind the tip took
			// the call. Recheck the window rather than fail; it still
			// reports a real retention gap as ErrRetentionGap.
			if err := l.waitForLaggingNode(ctx, err, &lagging); err != nil {
				return err
			}
			continue
		}
		lagging = 0
		if b.From != last+1 || b.To < b.From || b.To-b.From >= 200 || len(b.Facts) != int(b.To-b.From+1) {
			return fmt.Errorf("%w: incomplete batch %d..%d", ingest.ErrLedgerGap, b.From, b.To)
		}
		if b.To > b.Latest {
			return fmt.Errorf("sync: batch %d exceeds latest %d", b.To, b.Latest)
		}
		// Truncate the batch at StopLedger so we never commit past it.
		if l.StopLedger > 0 && b.To > l.StopLedger {
			n := l.StopLedger - b.From + 1
			b.Facts = b.Facts[:n]
			if len(b.Hashes) > int(n) {
				b.Hashes = b.Hashes[:n]
			}
			b.To = l.StopLedger
		}
		if l.VerifyBatch != nil {
			if err := l.VerifyBatch(ctx, b); err != nil {
				return err
			}
		}
		if l.Prefetch != nil {
			if err := l.Prefetch(ctx, b); err != nil {
				return fmt.Errorf("prefetch ledgers %d..%d: %w", b.From, b.To, err)
			}
		}
		// Start the next fetch before the commit, unless this batch ends the
		// run or reaches the tip the window reported.
		if !l.NoOverlap && b.To < b.Latest && (l.StopLedger == 0 || b.To < l.StopLedger) {
			next = l.fetchAhead(ctx, b.To+1)
		}
		if err := l.commit(ctx, b); err != nil {
			return err
		}
		for _, f := range b.Facts {
			if f.Protocol == 0 {
				continue
			}
			if haveProtocol && f.Protocol != protocol && l.Log != nil {
				l.Log.InfoContext(ctx, "protocol change", "ledger", f.Ledger, "from_protocol", protocol, "to_protocol", f.Protocol)
			}
			protocol, haveProtocol = f.Protocol, true
		}
		last = b.To

		if l.Progress != nil {
			m := BatchMetrics{
				Duration:       time.Since(fetchStart),
				FactsProcessed: len(b.Facts),
			}
			if l.RetryCounter != nil {
				m.RPCRetries = l.RetryCounter() - retriesBefore
			}
			l.Progress(last, b.Latest, false, m)
		}
		// Retry queued Wasm fetches after each batch in a separate transaction.
		if l.RetryWasmFetches != nil {
			tx, err := l.Store.Begin(ctx)
			if err != nil {
				return fmt.Errorf("begin retry transaction: %w", err)
			}
			if _, _, err := l.RetryWasmFetches(ctx, tx); err != nil {
				_ = tx.Rollback() // the retry error is the one to report
				return fmt.Errorf("retry wasm fetches: %w", err)
			}
			if err := tx.Commit(); err != nil {
				return fmt.Errorf("commit retry transaction: %w", err)
			}
		}
		// Exit cleanly once the stop point is committed.
		if l.StopLedger > 0 && last >= l.StopLedger {
			return nil
		}
		// Window calls getLatestLedger again before any caught_up report.
	}
}

// waitForLaggingNode decides whether a Window or Fetch error is a node
// behind the tip (ingest.ErrLedgerOutOfRange) that is worth another look.
// It returns err unchanged when err is anything else or the retries are
// spent, ctx.Err() if the context ends while waiting, and nil after the
// wait, when Run should recheck the window. Nothing is written either way.
func (l *Loop) waitForLaggingNode(ctx context.Context, err error, lagging *int) error {
	retries := l.LagRetries
	if retries <= 0 {
		retries = DefaultLagRetries
	}
	if !errors.Is(err, ingest.ErrLedgerOutOfRange) || *lagging >= retries {
		return err
	}
	*lagging++
	if l.Log != nil {
		l.Log.WarnContext(ctx, "rpc node behind the tip; rechecking the window", "attempt", *lagging, "of", retries, "err", err)
	}
	wait := l.LagRetryWait
	if wait <= 0 {
		wait = DefaultLagRetryWait
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// aheadFetch is one Source.Fetch running while the previous batch commits.
type aheadFetch struct {
	from   uint32
	cancel context.CancelFunc
	done   chan struct{}
	batch  ingest.Batch
	err    error
}

// fetchAhead starts fetching the batch that begins at from.
func (l *Loop) fetchAhead(ctx context.Context, from uint32) *aheadFetch {
	fctx, cancel := context.WithCancel(ctx)
	a := &aheadFetch{from: from, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(a.done)
		a.batch, a.err = l.Source.Fetch(fctx, from)
	}()
	return a
}

// wait returns the fetched batch once the fetch has finished.
func (a *aheadFetch) wait() (ingest.Batch, error) {
	<-a.done
	a.cancel()
	return a.batch, a.err
}

// discard cancels the fetch and waits for it to stop. Its result is dropped.
func (a *aheadFetch) discard() {
	a.cancel()
	<-a.done
}

func (l *Loop) resetThreshold() uint32 {
	if l.ResetThreshold > 0 {
		return l.ResetThreshold
	}
	return DefaultResetThreshold
}

// checkCheckpoint compares the stored ledger hash with the node's hash for
// the same ledger. A mismatch is ErrNetworkReset. It is skipped when no
// checkpoint exists yet (fresh or seed-only index), when the source cannot
// return hashes, or when the checkpoint ledger is outside the node's
// retention (the retention-gap check already guards that case).
func (l *Loop) checkCheckpoint(ctx context.Context, w ingest.Window) error {
	h, ok := l.Source.(LedgerHasher)
	if !ok {
		return nil
	}
	cp, err := l.Store.Checkpoint(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if cp.Ledger < w.Oldest || cp.Ledger > w.Latest {
		return nil
	}
	got, err := h.LedgerHash(ctx, cp.Ledger)
	if err != nil {
		return fmt.Errorf("checkpoint ledger %d: %w", cp.Ledger, err)
	}
	if got != cp.Hash {
		return fmt.Errorf("%w (ledger %d: index has hash %s, RPC has %s)", ErrNetworkReset, cp.Ledger, cp.Hash, got)
	}
	return nil
}

func (l *Loop) lastLedger(ctx context.Context) (uint32, error) {
	s, err := l.Store.State(ctx, store.KeyLastLedger)
	if errors.Is(err, store.ErrNotFound) {
		if l.StartLedger == 0 {
			return 0, errors.New("sync: first run requires --seed or --start-ledger")
		}
		return l.StartLedger - 1, nil
	}
	if err != nil {
		return 0, err
	}
	n, err := strconv.ParseUint(s, 10, 32)
	if err != nil {
		return 0, fmt.Errorf("invalid last_ledger %q: %w", s, err)
	}
	return uint32(n), nil
}

func (l *Loop) commit(ctx context.Context, b ingest.Batch) error {
	tx, err := l.Store.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // no-op after Commit
	for i, f := range b.Facts {
		if f.Ledger != b.From+uint32(i) {
			return ingest.ErrLedgerGap
		} // #nosec G115 -- batch has at most 200 ledgers
		if err := l.Apply(ctx, tx, f); err != nil {
			return fmt.Errorf("apply ledger %d: %w", f.Ledger, err)
		}
	}
	if err := tx.SetLastLedger(ctx, b.To); err != nil {
		return err
	}
	if len(b.Facts) > 0 {
		lastFact := b.Facts[len(b.Facts)-1]
		if lastFact.Protocol != 0 {
			if err := tx.SetLastProtocol(ctx, lastFact.Protocol); err != nil {
				return err
			}
		}
		if lastFact.Hash != "" {
			if err := tx.SetCheckpoint(ctx, store.Checkpoint{Ledger: lastFact.Ledger, Hash: lastFact.Hash}); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
