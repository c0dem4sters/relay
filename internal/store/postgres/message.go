package postgres

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/c0dem4sters/relay/internal/domain"
	"github.com/c0dem4sters/relay/internal/store/postgres/sqlcgen"
)

// MessageRepo is the Postgres-backed domain.MessageRepository.
type MessageRepo struct {
	q *sqlcgen.Queries
}

var _ domain.MessageRepository = (*MessageRepo)(nil)

// NewMessageRepo builds a MessageRepo over the given pool.
func NewMessageRepo(pool *pgxpool.Pool) *MessageRepo {
	return &MessageRepo{q: sqlcgen.New(pool)}
}

func (r *MessageRepo) Create(ctx context.Context, m domain.Message) (domain.Message, error) {
	row, err := r.q.CreateMessage(ctx, sqlcgen.CreateMessageParams{
		TenantID:       m.TenantID,
		EventType:      m.EventType,
		Payload:        m.Payload,
		IdempotencyKey: m.IdempotencyKey,
	})
	if err != nil {
		return domain.Message{}, wrapErr("create message", err)
	}
	return messageToDomain(row), nil
}

func (r *MessageRepo) GetByID(ctx context.Context, id uuid.UUID) (domain.Message, error) {
	row, err := r.q.GetMessage(ctx, id)
	if err != nil {
		return domain.Message{}, wrapErr("get message", err)
	}
	return messageToDomain(row), nil
}

func (r *MessageRepo) GetByIdempotencyKey(ctx context.Context, tenantID uuid.UUID, key string) (domain.Message, error) {
	row, err := r.q.GetMessageByIdempotencyKey(ctx, sqlcgen.GetMessageByIdempotencyKeyParams{
		TenantID:       tenantID,
		IdempotencyKey: &key,
	})
	if err != nil {
		return domain.Message{}, wrapErr("get message by idempotency key", err)
	}
	return messageToDomain(row), nil
}
