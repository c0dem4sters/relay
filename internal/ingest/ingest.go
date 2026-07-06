// Package ingest holds the event-acceptance logic: idempotent creation of a
// message and its fan-out into one delivery per matching active endpoint. It
// depends only on the domain repository ports, never on HTTP or SQL, so it is
// unit-testable with in-memory fakes and reused unchanged by any transport.
package ingest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"

	"github.com/c0dem4sters/relay/internal/domain"
)

// Service accepts events and fans them out to endpoints. Construct it with
// NewService; it is safe for concurrent use (it holds only repository ports).
type Service struct {
	messages   domain.MessageRepository
	endpoints  domain.EndpointRepository
	deliveries domain.DeliveryRepository
}

// NewService wires the repositories ingest needs.
func NewService(
	messages domain.MessageRepository,
	endpoints domain.EndpointRepository,
	deliveries domain.DeliveryRepository,
) *Service {
	return &Service{messages: messages, endpoints: endpoints, deliveries: deliveries}
}

// Result is the outcome of accepting an event.
type Result struct {
	// Message is the accepted (or, on a replay, the pre-existing) event.
	Message domain.Message
	// Deliveries are the deliveries associated with Message: the freshly fanned-out
	// ones on a first submission, or the existing ones on an idempotent replay.
	Deliveries []domain.Delivery
	// Replayed is true when an Idempotency-Key matched an earlier submission and no
	// new message was created.
	Replayed bool
}

// Accept records an event for tenantID and fans it out.
//
// If idempotencyKey is non-nil and a message already exists for (tenant, key),
// the existing message and its deliveries are returned with Replayed=true and no
// duplicate is created. Otherwise a new message is created and one pending
// delivery is created per active endpoint subscribed to eventType. The
// concurrent double-submit race (two posts of the same key) is resolved by
// catching the store's ErrDuplicate and re-fetching the winner.
func (s *Service) Accept(
	ctx context.Context,
	tenantID uuid.UUID,
	eventType string,
	payload json.RawMessage,
	idempotencyKey *string,
) (Result, error) {
	// Fast path: a previously seen key short-circuits before any write.
	if idempotencyKey != nil {
		existing, err := s.messages.GetByIdempotencyKey(ctx, tenantID, *idempotencyKey)
		if err == nil {
			return s.replay(ctx, existing)
		}
		if !errors.Is(err, domain.ErrNotFound) {
			return Result{}, fmt.Errorf("lookup idempotency key: %w", err)
		}
	}

	msg, err := s.messages.Create(ctx, domain.Message{
		TenantID:       tenantID,
		EventType:      eventType,
		Payload:        payload,
		IdempotencyKey: idempotencyKey,
	})
	if err != nil {
		// Lost the create race against a concurrent submission of the same key:
		// re-fetch the winner and replay it instead of surfacing a 500.
		if errors.Is(err, domain.ErrDuplicate) && idempotencyKey != nil {
			existing, getErr := s.messages.GetByIdempotencyKey(ctx, tenantID, *idempotencyKey)
			if getErr != nil {
				return Result{}, fmt.Errorf("re-fetch duplicate message: %w", getErr)
			}
			return s.replay(ctx, existing)
		}
		return Result{}, fmt.Errorf("create message: %w", err)
	}

	deliveries, err := s.fanOut(ctx, tenantID, eventType, msg.ID)
	if err != nil {
		return Result{}, err
	}
	return Result{Message: msg, Deliveries: deliveries, Replayed: false}, nil
}

// replay returns an existing message together with its already-created
// deliveries, for the idempotent-replay and duplicate-race paths.
func (s *Service) replay(ctx context.Context, msg domain.Message) (Result, error) {
	deliveries, err := s.deliveries.ListByMessage(ctx, msg.ID)
	if err != nil {
		return Result{}, fmt.Errorf("list deliveries for replay: %w", err)
	}
	return Result{Message: msg, Deliveries: deliveries, Replayed: true}, nil
}

// fanOut creates one pending delivery per active endpoint of tenantID that is
// subscribed to eventType. Soft-deleted endpoints are already excluded by the
// repository; inactive ones and non-matching subscriptions are filtered here.
func (s *Service) fanOut(
	ctx context.Context,
	tenantID uuid.UUID,
	eventType string,
	messageID uuid.UUID,
) ([]domain.Delivery, error) {
	endpoints, err := s.endpoints.ListByTenant(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list endpoints for fan-out: %w", err)
	}

	created := make([]domain.Delivery, 0, len(endpoints))
	for _, ep := range endpoints {
		if !ep.IsActive || !slices.Contains(ep.EventTypes, eventType) {
			continue
		}
		d, err := s.deliveries.Create(ctx, domain.Delivery{MessageID: messageID, EndpointID: ep.ID})
		if err != nil {
			return nil, fmt.Errorf("create delivery for endpoint %s: %w", ep.ID, err)
		}
		created = append(created, d)
	}
	return created, nil
}
