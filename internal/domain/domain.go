// Package domain is the hexagonal core of relay: the entity types every layer
// speaks in, and the repository ports (interfaces) that adapters implement.
//
// It depends only on the standard library plus github.com/google/uuid for
// identifiers. It must never import pgx, sqlc, chi, or any other infrastructure
// package -- the dependency arrows point inward, toward this package.
package domain

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

// ErrNotFound is the sentinel returned by every repository when a lookup matches
// no row. Callers compare with errors.Is(err, domain.ErrNotFound) rather than
// reaching for a driver-specific error, keeping the core free of infra types.
var ErrNotFound = errors.New("not found")

// ErrDuplicate is the sentinel a repository returns when an insert violates a
// uniqueness constraint (e.g. a message re-submitted under a tenant's existing
// idempotency key). It lets callers detect the concurrent-insert race without
// importing a driver-specific error, keeping the core free of infra types.
var ErrDuplicate = errors.New("duplicate")

// Tenant is a customer of relay. All other records hang off a tenant.
type Tenant struct {
	ID        uuid.UUID
	Name      string
	CreatedAt time.Time
}

// APIKey authenticates a tenant's API requests. Only the hash is stored; the
// plaintext key is shown once at creation time and never persisted.
type APIKey struct {
	ID        uuid.UUID
	TenantID  uuid.UUID
	KeyHash   string
	CreatedAt time.Time
}

// Endpoint is a delivery target owned by a tenant. Secret signs outgoing
// webhooks (HMAC, later increment). EventTypes is the allow-list of event types
// this endpoint is subscribed to; IsActive gates whether it receives anything.
type Endpoint struct {
	ID         uuid.UUID
	TenantID   uuid.UUID
	URL        string
	Secret     string
	EventTypes []string
	IsActive   bool
	CreatedAt  time.Time
}

// Message is an accepted event: one record per client submission. IdempotencyKey
// is optional (nil means the client supplied none); a non-nil key is unique per
// tenant, so re-submitting it does not create a duplicate message.
type Message struct {
	ID             uuid.UUID
	TenantID       uuid.UUID
	EventType      string
	Payload        json.RawMessage
	IdempotencyKey *string
	CreatedAt      time.Time
}

// DeliveryStatus is the lifecycle state of a single delivery.
type DeliveryStatus string

const (
	// DeliveryPending is a delivery waiting to be attempted (or retried) once
	// NextAttemptAt is reached.
	DeliveryPending DeliveryStatus = "pending"
	// DeliveryInFlight is a delivery a worker has claimed and is attempting.
	DeliveryInFlight DeliveryStatus = "in_flight"
	// DeliverySuccess is a delivery that received a 2xx response.
	DeliverySuccess DeliveryStatus = "success"
	// DeliveryExhausted is a delivery that ran out of retry budget (dead-letter).
	DeliveryExhausted DeliveryStatus = "exhausted"
)

// Delivery is one (message x endpoint) pair to be delivered. In the MVP the
// deliveries table doubles as the durable work queue: rows that are
// DeliveryPending with NextAttemptAt in the past are "due". LastStatusCode and
// LastError are nil until the first attempt records a result.
type Delivery struct {
	ID             uuid.UUID
	MessageID      uuid.UUID
	EndpointID     uuid.UUID
	Status         DeliveryStatus
	AttemptCount   int
	NextAttemptAt  time.Time
	LastStatusCode *int
	LastError      *string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	// ClaimToken is the fencing token a worker was handed when it claimed this
	// delivery. It is uuid.Nil for a never-claimed row. Every terminal/retry write
	// is fenced on it: a worker whose lease was reclaimed (and the row re-tokened)
	// finds its token stale and its write is dropped, so it cannot clobber the row
	// a newer worker now owns.
	ClaimToken uuid.UUID
}

// DeliveryDispatch is everything a worker needs to attempt one claimed delivery,
// gathered in a single row: the target endpoint (its URL and signing secret, and
// whether it is still active and not soft-deleted) plus the source message's
// event type and payload. EndpointDeleted is true when the endpoint has been
// soft-deleted; the worker refuses to deliver to a deleted or inactive endpoint.
// EndpointSecret is unused in v0.1 and reserved for the HMAC signer (increment 3).
type DeliveryDispatch struct {
	EndpointURL     string
	EndpointSecret  string
	EndpointActive  bool
	EndpointDeleted bool
	EventType       string
	Payload         json.RawMessage
}

// DeliveryAttempt is one immutable audit record per HTTP attempt against a
// delivery. StatusCode and Error are nil for a transport failure (timeout, DNS)
// that never yields an HTTP response.
type DeliveryAttempt struct {
	ID          uuid.UUID
	DeliveryID  uuid.UUID
	AttemptNo   int
	StatusCode  *int
	Error       *string
	DurationMs  int
	AttemptedAt time.Time
}
