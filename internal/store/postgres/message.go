package postgres

import (
	"context"
	"fmt"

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
		// A duplicate (tenant_id, idempotency_key) is a race, not a bug: another
		// concurrent submission of the same key won. Surface it as ErrDuplicate so
		// the ingest layer can re-fetch and replay. Both errors are wrapped so
		// errors.Is(err, domain.ErrDuplicate) and errors.As(err, *pgconn.PgError)
		// keep working.
		if isUniqueViolation(err) {
			return domain.Message{}, fmt.Errorf("create message: %w: %w", domain.ErrDuplicate, err)
		}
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
