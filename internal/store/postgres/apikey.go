package postgres

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/c0dem4sters/relay/internal/domain"
	"github.com/c0dem4sters/relay/internal/store/postgres/sqlcgen"
)

// APIKeyRepo is the Postgres-backed domain.APIKeyRepository.
type APIKeyRepo struct {
	q *sqlcgen.Queries
}

var _ domain.APIKeyRepository = (*APIKeyRepo)(nil)

// NewAPIKeyRepo builds an APIKeyRepo over the given pool.
func NewAPIKeyRepo(pool *pgxpool.Pool) *APIKeyRepo {
	return &APIKeyRepo{q: sqlcgen.New(pool)}
}

func (r *APIKeyRepo) Create(ctx context.Context, k domain.APIKey) (domain.APIKey, error) {
	row, err := r.q.CreateAPIKey(ctx, sqlcgen.CreateAPIKeyParams{
		TenantID: k.TenantID,
		KeyHash:  k.KeyHash,
	})
	if err != nil {
		return domain.APIKey{}, wrapErr("create api key", err)
	}
	return apiKeyToDomain(row), nil
}

func (r *APIKeyRepo) GetByHash(ctx context.Context, keyHash string) (domain.APIKey, error) {
	row, err := r.q.GetAPIKeyByHash(ctx, keyHash)
	if err != nil {
		return domain.APIKey{}, wrapErr("get api key by hash", err)
	}
	return apiKeyToDomain(row), nil
}
