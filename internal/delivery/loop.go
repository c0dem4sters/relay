package delivery

import (
	"context"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/c0dem4sters/relay/internal/domain"
)

// Claimer claims a batch of due deliveries. internal/dispatch.Claimer satisfies
// it; defining it here (at the point of use) keeps the delivery package free of
// a dependency on dispatch.
type Claimer interface {
	Claim(ctx context.Context) ([]domain.Delivery, error)
}

// DeliveryProcessor attempts one claimed delivery and persists the result.
// *Processor satisfies it; the interface lets the loop be unit-tested with a fake.
type DeliveryProcessor interface {
	Process(ctx context.Context, d domain.Delivery) error
}

// LoopOptions tunes the delivery loop.
type LoopOptions struct {
	// PollInterval is how often the loop claims a fresh batch.
	PollInterval time.Duration
	// Concurrency bounds how many deliveries are attempted at once.
	Concurrency int
	// DrainTimeout bounds how long shutdown waits for in-flight deliveries before
	// cancelling their contexts.
	DrainTimeout time.Duration
}

// RunLoop drives the worker's poll -> claim -> deliver cycle until ctx is
// cancelled, then drains: it stops claiming and lets in-flight deliveries finish
// (up to DrainTimeout, after which their contexts are cancelled). It always
// returns nil -- transient claim errors are logged, not fatal, because a webhook
// worker must survive a brief DB blip rather than crash-looping.
//
// In-flight deliveries run under a work context detached from ctx (via
// context.WithoutCancel), so a shutdown signal stops new claims immediately but
// does not rip the context out from under a delivery that is mid-flight; that
// context is only cancelled if the drain deadline is exceeded.
func RunLoop(ctx context.Context, claimer Claimer, processor DeliveryProcessor, opts LoopOptions, logger *slog.Logger) error {
	if logger == nil {
		logger = slog.Default()
	}
	if opts.Concurrency < 1 {
		opts.Concurrency = 1
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = time.Second
	}

	workCtx, cancelWork := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelWork()

	sem := make(chan struct{}, opts.Concurrency)
	var wg sync.WaitGroup

	// claimAndDispatch claims one batch and launches each delivery under the
	// concurrency limit. It stops launching (leaving already-claimed rows to be
	// reclaimed after their lease) the moment ctx is cancelled.
	claimAndDispatch := func() {
		batch, err := claimer.Claim(workCtx)
		if err != nil {
			if workCtx.Err() == nil {
				logger.Error("claim due deliveries", "error", err)
			}
			return
		}
		for _, d := range batch {
			select {
			case <-ctx.Done():
				return
			case sem <- struct{}{}:
			}
			wg.Add(1)
			go func(d domain.Delivery) {
				defer wg.Done()
				defer func() { <-sem }()
				// Panic isolation: one delivery blowing up must not crash the whole
				// worker. Recover, log with the stack, and leave the row 'in_flight'
				// so its lease expires and it is reclaimed.
				defer func() {
					if r := recover(); r != nil {
						logger.Warn("delivery panicked; left in_flight for reclaim",
							"delivery_id", d.ID, "panic", r, "stack", string(debug.Stack()))
					}
				}()
				if err := processor.Process(workCtx, d); err != nil {
					logger.Error("process delivery", "delivery_id", d.ID, "error", err)
				}
			}(d)
		}
	}

	ticker := time.NewTicker(opts.PollInterval)
	defer ticker.Stop()

	// One immediate pass so a freshly-started worker does not idle a full interval.
	if ctx.Err() == nil {
		claimAndDispatch()
	}

loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case <-ticker.C:
			claimAndDispatch()
		}
	}

	logger.Info("delivery loop draining in-flight deliveries", "timeout", opts.DrainTimeout.String())
	drained := make(chan struct{})
	go func() {
		wg.Wait()
		close(drained)
	}()

	if opts.DrainTimeout <= 0 {
		// No drain budget: cancel in-flight deliveries immediately rather than block
		// shutdown forever waiting on them.
		cancelWork()
		<-drained
		logger.Info("delivery loop drained (immediate cancel)")
		return nil
	}

	drainTimer := time.NewTimer(opts.DrainTimeout)
	defer drainTimer.Stop()
	select {
	case <-drained:
		logger.Info("delivery loop drained")
	case <-drainTimer.C:
		logger.Warn("drain timeout exceeded; cancelling in-flight deliveries")
		cancelWork()
		<-drained
	}
	return nil
}
