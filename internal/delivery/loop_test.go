package delivery_test

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/c0dem4sters/relay/internal/delivery"
	"github.com/c0dem4sters/relay/internal/domain"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// fakeClaimer serves one batch of deliveries exactly once, then always empty. It
// is safe for concurrent use.
type fakeClaimer struct {
	mu    sync.Mutex
	batch []domain.Delivery
	done  bool
}

func (f *fakeClaimer) Claim(context.Context) ([]domain.Delivery, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.done {
		return nil, nil
	}
	f.done = true
	return f.batch, nil
}

// fakeProcessor counts calls and tracks the peak concurrency it observed.
type fakeProcessor struct {
	processed atomic.Int64
	inFlight  atomic.Int64
	peak      atomic.Int64
	hold      time.Duration
	blockCtx  bool // when true, block until the delivery's context is cancelled
}

func (f *fakeProcessor) Process(ctx context.Context, _ domain.Delivery) error {
	cur := f.inFlight.Add(1)
	for {
		peak := f.peak.Load()
		if cur <= peak || f.peak.CompareAndSwap(peak, cur) {
			break
		}
	}
	if f.blockCtx {
		<-ctx.Done()
	} else if f.hold > 0 {
		time.Sleep(f.hold)
	}
	f.inFlight.Add(-1)
	f.processed.Add(1)
	return nil
}

func makeBatch(n int) []domain.Delivery {
	out := make([]domain.Delivery, n)
	for i := range out {
		out[i] = domain.Delivery{ID: uuid.New()}
	}
	return out
}

// waitFor polls cond every millisecond until it is true or the deadline passes.
func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("condition not met within %s", timeout)
}

// TestRunLoopBoundsConcurrency proves the worker pool never runs more than the
// configured number of deliveries at once, while still achieving real parallelism.
func TestRunLoopBoundsConcurrency(t *testing.T) {
	const batch, concurrency = 20, 4
	claimer := &fakeClaimer{batch: makeBatch(batch)}
	proc := &fakeProcessor{hold: 10 * time.Millisecond}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- delivery.RunLoop(ctx, claimer, proc, delivery.LoopOptions{
			PollInterval: 5 * time.Millisecond,
			Concurrency:  concurrency,
			DrainTimeout: 2 * time.Second,
		}, discardLogger())
	}()

	// Let the whole batch drain (throttled to `concurrency` at a time), then stop.
	waitFor(t, 3*time.Second, func() bool { return proc.processed.Load() == batch })
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("RunLoop returned error: %v", err)
	}

	if peak := proc.peak.Load(); peak > concurrency {
		t.Errorf("peak concurrency %d exceeded limit %d", peak, concurrency)
	}
	if peak := proc.peak.Load(); peak < 2 {
		t.Errorf("peak concurrency %d; expected real parallelism (>=2)", peak)
	}
}

// TestRunLoopDrainsInFlight proves that deliveries already in flight at shutdown
// are allowed to finish (not dropped or cancelled) within the drain window.
func TestRunLoopDrainsInFlight(t *testing.T) {
	// batch == concurrency, so all are launched on the first pass and are in flight
	// when we signal shutdown.
	claimer := &fakeClaimer{batch: makeBatch(4)}
	proc := &fakeProcessor{hold: 40 * time.Millisecond}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- delivery.RunLoop(ctx, claimer, proc, delivery.LoopOptions{
			PollInterval: 5 * time.Millisecond,
			Concurrency:  4,
			DrainTimeout: 2 * time.Second,
		}, discardLogger())
	}()

	// Cancel while the four deliveries are mid-flight.
	waitFor(t, time.Second, func() bool { return proc.inFlight.Load() == 4 })
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunLoop returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunLoop did not return after cancel (drain hung)")
	}
	if got := proc.processed.Load(); got != 4 {
		t.Errorf("processed %d, want all 4 in-flight deliveries drained to completion", got)
	}
}

// TestRunLoopDrainTimeoutCancelsInFlight proves that a delivery which ignores
// shutdown is force-cancelled once the drain deadline passes, so the worker
// cannot hang forever.
func TestRunLoopDrainTimeoutCancelsInFlight(t *testing.T) {
	claimer := &fakeClaimer{batch: makeBatch(2)}
	proc := &fakeProcessor{blockCtx: true} // finishes only when its ctx is cancelled

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- delivery.RunLoop(ctx, claimer, proc, delivery.LoopOptions{
			PollInterval: 5 * time.Millisecond,
			Concurrency:  4,
			DrainTimeout: 50 * time.Millisecond,
		}, discardLogger())
	}()

	time.Sleep(40 * time.Millisecond)
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RunLoop returned error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunLoop did not return; drain timeout failed to cancel in-flight work")
	}
	if got := proc.processed.Load(); got != 2 {
		t.Errorf("processed %d, want 2 (force-cancel should let them return)", got)
	}
}
