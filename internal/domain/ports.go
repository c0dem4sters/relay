package domain

import (
	"context"
	"time"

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

// DeliveryClaimer is the worker-side claim port. It is kept separate from the
// api-side DeliveryRepository (ISP) so only the worker depends on it, and so
// adding worker methods never widens the interface the HTTP layer is built with.
type DeliveryClaimer interface {
	// ClaimDue atomically claims up to limit deliveries that are due, in a single
	// UPDATE ... FOR UPDATE SKIP LOCKED. For each claimed row it: marks it
	// 'in_flight', extends NextAttemptAt by lease (the crash-recovery window),
	// increments AttemptCount (the claim OWNS the count -- it counts dispatches),
	// and mints a fresh ClaimToken (the fence). It returns the claimed rows with
	// their already-incremented AttemptCount and new ClaimToken. "Due" includes
	// 'in_flight' rows whose lease has expired, so this reclaims work abandoned by
	// a crashed worker (and re-tokening it fences out the crashed worker's late
	// writes). lease MUST exceed the delivery timeout by a margin, or a slow (not
	// crashed) delivery can be reclaimed and sent twice.
	ClaimDue(ctx context.Context, limit int, lease time.Duration) ([]Delivery, error)
}

// DeliveryProcessorStore is the worker-side port for attempting a claimed
// delivery and recording its outcome. Separate from DeliveryRepository for the
// same ISP reason as DeliveryClaimer.
//
// The three terminal/retry writes are fenced on the claim token: each returns
// applied=false (not an error) when it matched 0 rows, meaning this worker's lease
// was reclaimed by another worker and the write must be dropped -- the reclaimer
// owns the row now. None of them touch attempt_count; the claim owns it.
type DeliveryProcessorStore interface {
	// GetDispatch returns the endpoint + message context needed to attempt the
	// delivery with the given id, or ErrNotFound. It surfaces soft-deleted and
	// inactive endpoints (via the returned flags) rather than hiding them, so the
	// worker can refuse to deliver to them.
	GetDispatch(ctx context.Context, deliveryID uuid.UUID) (DeliveryDispatch, error)
	// RecordAttempt appends an immutable attempt audit record and returns it with
	// the store-assigned ID and AttemptedAt.
	RecordAttempt(ctx context.Context, a DeliveryAttempt) (DeliveryAttempt, error)
	// MarkSucceeded moves the delivery to 'success', sets last_status_code, clears
	// last_error, and bumps updated_at -- but only if claimToken still matches.
	// applied is false when the fence rejected the write (lease reclaimed).
	MarkSucceeded(ctx context.Context, id, claimToken uuid.UUID, statusCode int) (applied bool, err error)
	// Reschedule moves the delivery back to 'pending' for a later retry: pushes
	// next_attempt_at out by backoff (measured from the DB clock), records the last
	// status/error, and bumps updated_at -- only if claimToken still matches.
	Reschedule(ctx context.Context, id, claimToken uuid.UUID, backoff time.Duration, statusCode *int, errMsg *string) (applied bool, err error)
	// MarkExhausted moves the delivery to the terminal 'exhausted' (dead-letter)
	// state: records the last status/error and bumps updated_at -- only if
	// claimToken still matches.
	MarkExhausted(ctx context.Context, id, claimToken uuid.UUID, statusCode *int, errMsg *string) (applied bool, err error)
}
