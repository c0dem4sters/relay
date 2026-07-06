package postgres

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/c0dem4sters/relay/internal/domain"
	"github.com/c0dem4sters/relay/internal/store/postgres/sqlcgen"
)

// DeliveryRepo is the Postgres-backed domain.DeliveryRepository.
type DeliveryRepo struct {
	q *sqlcgen.Queries
}

var _ domain.DeliveryRepository = (*DeliveryRepo)(nil)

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
