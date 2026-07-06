package postgres

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/c0dem4sters/relay/internal/domain"
	"github.com/c0dem4sters/relay/internal/store/postgres/sqlcgen"
)

// DeliveryRepo is the Postgres-backed delivery store. It implements both the
// api-side DeliveryRepository (CRUD + audit) and the worker-side claim/process
// ports.
type DeliveryRepo struct {
	q *sqlcgen.Queries
}

var (
	_ domain.DeliveryRepository     = (*DeliveryRepo)(nil)
	_ domain.DeliveryClaimer        = (*DeliveryRepo)(nil)
	_ domain.DeliveryProcessorStore = (*DeliveryRepo)(nil)
)

// NewDeliveryRepo builds a DeliveryRepo over the given pool.
func NewDeliveryRepo(pool *pgxpool.Pool) *DeliveryRepo {
	return &DeliveryRepo{q: sqlcgen.New(pool)}
}

func (r *DeliveryRepo) Create(ctx context.Context, d domain.Delivery) (domain.Delivery, error) {
	row, err := r.q.CreateDelivery(ctx, sqlcgen.CreateDeliveryParams{
		MessageID:  d.MessageID,
		EndpointID: d.EndpointID,
	})
	if err != nil {
		return domain.Delivery{}, wrapErr("create delivery", err)
	}
	return deliveryToDomain(row), nil
}

func (r *DeliveryRepo) GetByID(ctx context.Context, id uuid.UUID) (domain.Delivery, error) {
	row, err := r.q.GetDelivery(ctx, id)
	if err != nil {
		return domain.Delivery{}, wrapErr("get delivery", err)
	}
	return deliveryToDomain(row), nil
}

// ListDue runs the claim query on the pool (autocommit). The FOR UPDATE SKIP
// LOCKED in the query lets concurrent callers avoid the same rows; the row locks
// live only for the statement here, so the transactional "claim then mark
// in_flight" flow is wired by the dispatcher in a later increment.
func (r *DeliveryRepo) ListDue(ctx context.Context, limit int) ([]domain.Delivery, error) {
	rows, err := r.q.ListDueDeliveries(ctx, int32(limit))
	if err != nil {
		return nil, wrapErr("list due deliveries", err)
	}
	return deliveriesToDomain(rows), nil
}

// ClaimDue atomically claims up to limit due deliveries in a single UPDATE ...
// FOR UPDATE SKIP LOCKED, leasing each for the given duration. See the domain
// DeliveryClaimer port and the ClaimDueDeliveries query for the crash-recovery
// and no-double-dispatch semantics. The lease is passed to the DB as seconds.
func (r *DeliveryRepo) ClaimDue(ctx context.Context, limit int, lease time.Duration) ([]domain.Delivery, error) {
	rows, err := r.q.ClaimDueDeliveries(ctx, sqlcgen.ClaimDueDeliveriesParams{
		LeaseSeconds: lease.Seconds(),
		ClaimLimit:   int32(limit),
	})
	if err != nil {
		return nil, wrapErr("claim due deliveries", err)
	}
	return deliveriesToDomain(rows), nil
}

// GetDispatch returns the endpoint + message context for a claimed delivery.
func (r *DeliveryRepo) GetDispatch(ctx context.Context, deliveryID uuid.UUID) (domain.DeliveryDispatch, error) {
	row, err := r.q.GetDeliveryDispatch(ctx, deliveryID)
	if err != nil {
		return domain.DeliveryDispatch{}, wrapErr("get delivery dispatch", err)
	}
	return dispatchToDomain(row), nil
}

// MarkSucceeded records a terminal successful delivery, fenced on claimToken.
// applied is false when the fence matched 0 rows (this worker's lease was
// reclaimed); that is not an error.
func (r *DeliveryRepo) MarkSucceeded(ctx context.Context, id, claimToken uuid.UUID, statusCode int) (bool, error) {
	code := int32(statusCode)
	n, err := r.q.MarkDeliverySucceeded(ctx, sqlcgen.MarkDeliverySucceededParams{
		StatusCode: &code,
		ID:         id,
		ClaimToken: uuidToPg(claimToken),
	})
	if err != nil {
		return false, wrapErr("mark delivery succeeded", err)
	}
	return n > 0, nil
}

// Reschedule returns the delivery to 'pending', pushing next_attempt_at out by
// backoff (computed on the DB clock) for a later retry, fenced on claimToken.
func (r *DeliveryRepo) Reschedule(ctx context.Context, id, claimToken uuid.UUID, backoff time.Duration, statusCode *int, errMsg *string) (bool, error) {
	n, err := r.q.RescheduleDelivery(ctx, sqlcgen.RescheduleDeliveryParams{
		BackoffSeconds: backoff.Seconds(),
		StatusCode:     intPtrToInt32Ptr(statusCode),
		Error:          errMsg,
		ID:             id,
		ClaimToken:     uuidToPg(claimToken),
	})
	if err != nil {
		return false, wrapErr("reschedule delivery", err)
	}
	return n > 0, nil
}

// MarkExhausted records a terminal failed (dead-letter) delivery, fenced on
// claimToken.
func (r *DeliveryRepo) MarkExhausted(ctx context.Context, id, claimToken uuid.UUID, statusCode *int, errMsg *string) (bool, error) {
	n, err := r.q.MarkDeliveryExhausted(ctx, sqlcgen.MarkDeliveryExhaustedParams{
		StatusCode: intPtrToInt32Ptr(statusCode),
		Error:      errMsg,
		ID:         id,
		ClaimToken: uuidToPg(claimToken),
	})
	if err != nil {
		return false, wrapErr("mark delivery exhausted", err)
	}
	return n > 0, nil
}

// ListByMessage returns all deliveries fanned out from a single message.
func (r *DeliveryRepo) ListByMessage(ctx context.Context, messageID uuid.UUID) ([]domain.Delivery, error) {
	rows, err := r.q.ListDeliveriesByMessage(ctx, messageID)
	if err != nil {
		return nil, wrapErr("list deliveries by message", err)
	}
	return deliveriesToDomain(rows), nil
}

// ListAttempts returns a delivery's immutable attempt audit trail in order.
func (r *DeliveryRepo) ListAttempts(ctx context.Context, deliveryID uuid.UUID) ([]domain.DeliveryAttempt, error) {
	rows, err := r.q.ListDeliveryAttempts(ctx, deliveryID)
	if err != nil {
		return nil, wrapErr("list delivery attempts", err)
	}
	return deliveryAttemptsToDomain(rows), nil
}

func (r *DeliveryRepo) RecordAttempt(ctx context.Context, a domain.DeliveryAttempt) (domain.DeliveryAttempt, error) {
	row, err := r.q.CreateDeliveryAttempt(ctx, sqlcgen.CreateDeliveryAttemptParams{
		DeliveryID: a.DeliveryID,
		AttemptNo:  int32(a.AttemptNo),
		StatusCode: intPtrToInt32Ptr(a.StatusCode),
		Error:      a.Error,
		DurationMs: int32(a.DurationMs),
	})
	if err != nil {
		return domain.DeliveryAttempt{}, wrapErr("record delivery attempt", err)
	}
	return deliveryAttemptToDomain(row), nil
}
