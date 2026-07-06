package domain

import (
	"context"

	"github.com/google/uuid"
)

// TenantRepository persists tenants.
type TenantRepository interface {
	// Create inserts t and returns it with the store-assigned ID and CreatedAt.
	Create(ctx context.Context, t Tenant) (Tenant, error)
	// GetByID returns the tenant with the given id, or ErrNotFound.
	GetByID(ctx context.Context, id uuid.UUID) (Tenant, error)
}

// APIKeyRepository persists API keys and looks them up by hash for auth.
type APIKeyRepository interface {
	// Create inserts k and returns it with the store-assigned ID and CreatedAt.
	Create(ctx context.Context, k APIKey) (APIKey, error)
	// GetByHash returns the API key whose stored hash equals keyHash, or
	// ErrNotFound. This is the auth hot path (single unique-index probe).
	GetByHash(ctx context.Context, keyHash string) (APIKey, error)
}

// EndpointRepository persists a tenant's delivery endpoints.
type EndpointRepository interface {
	// Create inserts e and returns it with the store-assigned ID and CreatedAt.
	Create(ctx context.Context, e Endpoint) (Endpoint, error)
	// GetByID returns the endpoint with the given id, or ErrNotFound.
	GetByID(ctx context.Context, id uuid.UUID) (Endpoint, error)
	// ListByTenant returns all endpoints owned by tenantID, oldest first (never
	// nil; empty slice when the tenant has none).
	ListByTenant(ctx context.Context, tenantID uuid.UUID) ([]Endpoint, error)
	// Update overwrites the mutable fields (URL, Secret, EventTypes, IsActive) of
	// the endpoint identified by e.ID and returns the updated row, or ErrNotFound
	// (a soft-deleted endpoint is treated as not found and cannot be updated).
	Update(ctx context.Context, e Endpoint) (Endpoint, error)
	// Delete soft-deletes the endpoint with the given id: it is thereafter
	// invisible to GetByID/ListByTenant and immutable, but its deliveries and
	// attempt history are preserved. Returns ErrNotFound if no live endpoint has
	// that id (including one already deleted).
	Delete(ctx context.Context, id uuid.UUID) error
}

// MessageRepository persists accepted events.
type MessageRepository interface {
	// Create inserts m and returns it with the store-assigned ID and CreatedAt.
	Create(ctx context.Context, m Message) (Message, error)
	// GetByID returns the message with the given id, or ErrNotFound.
	GetByID(ctx context.Context, id uuid.UUID) (Message, error)
	// GetByIdempotencyKey returns the message a tenant previously submitted under
	// key, or ErrNotFound. Used to short-circuit duplicate submissions.
	GetByIdempotencyKey(ctx context.Context, tenantID uuid.UUID, key string) (Message, error)
}

// DeliveryRepository persists deliveries and their attempt audit trail.
type DeliveryRepository interface {
	// Create inserts d and returns it with the store-assigned ID, status
	// (pending), timestamps, and next-attempt time defaulted by the store.
	Create(ctx context.Context, d Delivery) (Delivery, error)
	// GetByID returns the delivery with the given id, or ErrNotFound.
	GetByID(ctx context.Context, id uuid.UUID) (Delivery, error)
	// ListDue returns up to limit pending deliveries whose NextAttemptAt has
	// passed, oldest first. It is the claim query the dispatcher uses; see the
	// adapter for the FOR UPDATE SKIP LOCKED / transaction semantics.
	ListDue(ctx context.Context, limit int) ([]Delivery, error)
	// ListByMessage returns all deliveries fanned out from the given message,
	// oldest first (never nil; empty slice when the message has none). Backs the
	// event status view (GET /v1/events/{id}).
	ListByMessage(ctx context.Context, messageID uuid.UUID) ([]Delivery, error)
	// RecordAttempt appends an immutable attempt audit record and returns it with
	// the store-assigned ID and AttemptedAt.
	RecordAttempt(ctx context.Context, a DeliveryAttempt) (DeliveryAttempt, error)
	// ListAttempts returns a delivery's immutable attempt audit trail in attempt
	// order (never nil; empty slice when there are none). Backs the delivery view
	// (GET /v1/deliveries/{id}).
	ListAttempts(ctx context.Context, deliveryID uuid.UUID) ([]DeliveryAttempt, error)
}
