package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/c0dem4sters/relay/internal/domain"
)

// Processor attempts one claimed delivery and persists the outcome per the retry
// policy. It is the send stage's use-case orchestrator: it resolves the delivery
// context, refuses inactive/soft-deleted endpoints, performs the HTTP attempt,
// records the audit row, and moves the delivery to success / pending(+backoff) /
// exhausted -- fencing every write on the claim token so a worker whose lease was
// reclaimed cannot clobber the row. It is safe for concurrent use across the pool.
type Processor struct {
	store       domain.DeliveryProcessorStore
	sender      *Sender
	backoff     Backoff
	maxAttempts int
	leaseMargin time.Duration
	logger      *slog.Logger
}

// NewProcessor wires a Processor. maxAttempts is floored at 1; leaseMargin is the
// buffer subtracted from the claimed row's next_attempt_at to form the per-attempt
// deadline (so the worker fails fast before its lease can expire) and is floored
// at a small positive value; a nil logger falls back to slog.Default.
func NewProcessor(store domain.DeliveryProcessorStore, sender *Sender, backoff Backoff, maxAttempts int, leaseMargin time.Duration, logger *slog.Logger) *Processor {
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	if leaseMargin <= 0 {
		leaseMargin = 100 * time.Millisecond
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Processor{store: store, sender: sender, backoff: backoff, maxAttempts: maxAttempts, leaseMargin: leaseMargin, logger: logger}
}

// Process attempts the claimed delivery d and persists its result. d carries the
// AttemptCount already incremented by the claim (the claim owns the count), so
// this dispatch's number IS d.AttemptCount. Every state write is fenced on
// d.ClaimToken: if the fence rejects it (applied=false), this worker's lease was
// reclaimed and the write is dropped -- the reclaimer owns the row now.
//
// A returned error means the outcome could not be persisted (a DB failure) and the
// delivery is left 'in_flight'; its lease will expire and it will be reclaimed --
// the at-least-once contract. A nil error means the delivery reached a
// well-defined next state (or was correctly abandoned to its reclaimer).
//
// The whole call runs under a deadline derived from the lease (next_attempt_at -
// leaseMargin), so a worker that has already blown its lease fails fast before it
// can issue a stale write -- defense-in-depth alongside the fence.
func (p *Processor) Process(ctx context.Context, d domain.Delivery) error {
	// NOTE: this compares an absolute DB timestamptz (next_attempt_at, = claim time
	// + lease on the Postgres clock) against the worker's LOCAL wall clock. That is
	// safe on the single-host docker-compose target, but assumes NTP-synced clocks:
	// a multi-host v0.2 deployment must revisit this, since bounded clock skew eats
	// into LeaseMargin (a worker whose clock lags the DB could keep running slightly
	// past its real lease).
	deadline := d.NextAttemptAt.Add(-p.leaseMargin)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()

	disp, err := p.store.GetDispatch(ctx, d.ID)
	if err != nil {
		return fmt.Errorf("load dispatch context for delivery %s: %w", d.ID, err)
	}

	// Refuse soft-deleted or inactive endpoints: terminal, with no HTTP attempt
	// (and no attempt audit row, since nothing was attempted). attempt_count still
	// reflects this dispatch (the claim incremented it).
	if disp.EndpointDeleted || !disp.EndpointActive {
		reason := "endpoint inactive or soft-deleted; delivery not attempted"
		applied, err := p.store.MarkExhausted(ctx, d.ID, d.ClaimToken, nil, &reason)
		if err != nil {
			return fmt.Errorf("mark exhausted (inactive endpoint) %s: %w", d.ID, err)
		}
		if !applied {
			p.logStaleWrite(d.ID, "mark-exhausted-inactive")
			return nil
		}
		p.logger.Info("delivery skipped: endpoint inactive or deleted",
			"delivery_id", d.ID, "endpoint_active", disp.EndpointActive, "endpoint_deleted", disp.EndpointDeleted)
		return nil
	}

	attemptNo := d.AttemptCount
	out := p.sender.Send(ctx, disp.EndpointURL, disp.Payload)
	statusPtr, attemptErrPtr := attemptAudit(out)

	if _, err := p.store.RecordAttempt(ctx, domain.DeliveryAttempt{
		DeliveryID: d.ID,
		AttemptNo:  attemptNo,
		StatusCode: statusPtr,
		Error:      attemptErrPtr,
		DurationMs: int(out.Duration.Milliseconds()),
	}); err != nil {
		return fmt.Errorf("record attempt %d for delivery %s: %w", attemptNo, d.ID, err)
	}

	switch {
	case out.Succeeded():
		applied, err := p.store.MarkSucceeded(ctx, d.ID, d.ClaimToken, out.StatusCode)
		if err != nil {
			return fmt.Errorf("mark succeeded %s: %w", d.ID, err)
		}
		if !applied {
			p.logStaleWrite(d.ID, "mark-succeeded")
			return nil
		}
		p.logger.Info("delivery succeeded", "delivery_id", d.ID, "attempt", attemptNo, "status", out.StatusCode)
		return nil

	case attemptNo >= p.maxAttempts:
		reason := failureReason(out)
		applied, err := p.store.MarkExhausted(ctx, d.ID, d.ClaimToken, statusPtr, reason)
		if err != nil {
			return fmt.Errorf("mark exhausted %s: %w", d.ID, err)
		}
		if !applied {
			p.logStaleWrite(d.ID, "mark-exhausted")
			return nil
		}
		p.logger.Warn("delivery exhausted", "delivery_id", d.ID, "attempts", attemptNo, "status", out.StatusCode, "error", out.Err)
		return nil

	default:
		reason := failureReason(out)
		wait := p.backoff.Delay(attemptNo)
		applied, err := p.store.Reschedule(ctx, d.ID, d.ClaimToken, wait, statusPtr, reason)
		if err != nil {
			return fmt.Errorf("reschedule %s: %w", d.ID, err)
		}
		if !applied {
			p.logStaleWrite(d.ID, "reschedule")
			return nil
		}
		p.logger.Info("delivery scheduled for retry",
			"delivery_id", d.ID, "attempt", attemptNo, "status", out.StatusCode, "backoff", wait.String())
		return nil
	}
}

// logStaleWrite warns that a fenced write was dropped because this worker lost its
// lease (the row was reclaimed and re-tokened by another worker).
func (p *Processor) logStaleWrite(id uuid.UUID, op string) {
	p.logger.Warn("dropped stale write: lease reclaimed by another worker",
		"delivery_id", id, "op", op)
}

// attemptAudit maps a SendOutcome to the nullable (status_code, error) columns of
// a delivery_attempts row. On a transport failure there is no HTTP status, so the
// status is nil and the error is set; on an HTTP response the status is set and
// the error is nil (the code carries a non-2xx result).
func attemptAudit(out SendOutcome) (statusPtr *int, errPtr *string) {
	if out.Err != nil {
		msg := out.Err.Error()
		return nil, &msg
	}
	code := out.StatusCode
	return &code, nil
}

// failureReason produces a human-readable last_error for a failed delivery so a
// dead-lettered (exhausted) or retried row never carries a NULL reason: the
// transport error for a transport failure, or "received HTTP <code>" for a
// non-2xx response. It returns nil when the outcome was a success.
func failureReason(out SendOutcome) *string {
	switch {
	case out.Err != nil:
		msg := out.Err.Error()
		return &msg
	case !out.Succeeded():
		msg := fmt.Sprintf("received HTTP %d", out.StatusCode)
		return &msg
	default:
		return nil
	}
}
