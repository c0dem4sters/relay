package postgres

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/c0dem4sters/relay/internal/domain"
	"github.com/c0dem4sters/relay/internal/store/postgres/sqlcgen"
)

// EndpointRepo is the Postgres-backed domain.EndpointRepository.
type EndpointRepo struct {
	q *sqlcgen.Queries
}

var _ domain.EndpointRepository = (*EndpointRepo)(nil)

// NewEndpointRepo builds an EndpointRepo over the given pool.
func NewEndpointRepo(pool *pgxpool.Pool) *EndpointRepo {
	return &EndpointRepo{q: sqlcgen.New(pool)}
}

func (r *EndpointRepo) Create(ctx context.Context, e domain.Endpoint) (domain.Endpoint, error) {
	row, err := r.q.CreateEndpoint(ctx, sqlcgen.CreateEndpointParams{
		TenantID:   e.TenantID,
		Url:        e.URL,
		Secret:     e.Secret,
		EventTypes: e.EventTypes,
		IsActive:   e.IsActive,
	})
	if err != nil {
		return domain.Endpoint{}, wrapErr("create endpoint", err)
	}
	return endpointToDomain(row), nil
}

func (r *EndpointRepo) GetByID(ctx context.Context, id uuid.UUID) (domain.Endpoint, error) {
	row, err := r.q.GetEndpoint(ctx, id)
	if err != nil {
		return domain.Endpoint{}, wrapErr("get endpoint", err)
	}
	return endpointToDomain(row), nil
}

func (r *EndpointRepo) ListByTenant(ctx context.Context, tenantID uuid.UUID) ([]domain.Endpoint, error) {
	rows, err := r.q.ListEndpointsByTenant(ctx, tenantID)
	if err != nil {
		return nil, wrapErr("list endpoints by tenant", err)
	}
	return endpointsToDomain(rows), nil
}

func (r *EndpointRepo) Update(ctx context.Context, e domain.Endpoint) (domain.Endpoint, error) {
	row, err := r.q.UpdateEndpoint(ctx, sqlcgen.UpdateEndpointParams{
		ID:         e.ID,
		Url:        e.URL,
		Secret:     e.Secret,
		EventTypes: e.EventTypes,
		IsActive:   e.IsActive,
	})
	if err != nil {
		return domain.Endpoint{}, wrapErr("update endpoint", err)
	}
	return endpointToDomain(row), nil
}

func (r *EndpointRepo) Delete(ctx context.Context, id uuid.UUID) error {
	rows, err := r.q.DeleteEndpoint(ctx, id)
	if err != nil {
		return wrapErr("delete endpoint", err)
	}
	// The soft-delete UPDATE affects 0 rows when the id matches no live endpoint
	// (nonexistent or already deleted); surface that as ErrNotFound so Delete has
	// the same "missing row" contract as the getters.
	if rows == 0 {
		return fmt.Errorf("delete endpoint: %w", domain.ErrNotFound)
	}
	return nil
}
