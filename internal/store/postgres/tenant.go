package postgres

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/c0dem4sters/relay/internal/domain"
	"github.com/c0dem4sters/relay/internal/store/postgres/sqlcgen"
)

// TenantRepo is the Postgres-backed domain.TenantRepository.
type TenantRepo struct {
	q *sqlcgen.Queries
}

var _ domain.TenantRepository = (*TenantRepo)(nil)

// NewTenantRepo builds a TenantRepo over the given pool.
func NewTenantRepo(pool *pgxpool.Pool) *TenantRepo {
	return &TenantRepo{q: sqlcgen.New(pool)}
}

func (r *TenantRepo) Create(ctx context.Context, t domain.Tenant) (domain.Tenant, error) {
	row, err := r.q.CreateTenant(ctx, t.Name)
	if err != nil {
		return domain.Tenant{}, wrapErr("create tenant", err)
	}
	return tenantToDomain(row), nil
}

func (r *TenantRepo) GetByID(ctx context.Context, id uuid.UUID) (domain.Tenant, error) {
	row, err := r.q.GetTenant(ctx, id)
	if err != nil {
		return domain.Tenant{}, wrapErr("get tenant", err)
	}
	return tenantToDomain(row), nil
}
