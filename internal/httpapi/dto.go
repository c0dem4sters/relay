package httpapi

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/c0dem4sters/relay/internal/domain"
)

// ---- endpoint DTOs ---------------------------------------------------------

// createEndpointRequest is the body of POST /v1/endpoints. Secret is optional;
// when omitted the server generates one. IsActive defaults to true when omitted.
type createEndpointRequest struct {
	URL        string   `json:"url"`
	EventTypes []string `json:"event_types"`
	Secret     string   `json:"secret"`
	IsActive   *bool    `json:"is_active"`
}

// patchEndpointRequest is the body of PATCH /v1/endpoints/{id}. Every field is a
// pointer so an omitted field is left unchanged (true PATCH semantics).
type patchEndpointRequest struct {
	URL        *string   `json:"url"`
	EventTypes *[]string `json:"event_types"`
	IsActive   *bool     `json:"is_active"`
}

// endpointResponse is the API view of an endpoint. Secret is returned so the
// tenant can configure signature verification on their receiver.
type endpointResponse struct {
	ID         uuid.UUID `json:"id"`
	URL        string    `json:"url"`
	EventTypes []string  `json:"event_types"`
	IsActive   bool      `json:"is_active"`
	Secret     string    `json:"secret"`
	CreatedAt  time.Time `json:"created_at"`
}

func toEndpointResponse(e domain.Endpoint) endpointResponse {
	return endpointResponse{
		ID:         e.ID,
		URL:        e.URL,
		EventTypes: e.EventTypes,
		IsActive:   e.IsActive,
		Secret:     e.Secret,
		CreatedAt:  e.CreatedAt,
	}
}

// ---- event / delivery DTOs -------------------------------------------------

// createEventRequest is the body of POST /v1/events.
type createEventRequest struct {
	EventType string          `json:"event_type"`
	Payload   json.RawMessage `json:"payload"`
}

// deliverySummary is the compact delivery view returned when an event is
// accepted (POST /v1/events response).
type deliverySummary struct {
	ID         uuid.UUID `json:"id"`
	EndpointID uuid.UUID `json:"endpoint_id"`
	Status     string    `json:"status"`
}

// createEventResponse is the 202 body of POST /v1/events.
type createEventResponse struct {
	EventID    uuid.UUID         `json:"event_id"`
	Deliveries []deliverySummary `json:"deliveries"`
}

// deliveryStatus is the per-delivery status view embedded in an event response.
type deliveryStatus struct {
	ID            uuid.UUID `json:"id"`
	EndpointID    uuid.UUID `json:"endpoint_id"`
	Status        string    `json:"status"`
	AttemptCount  int       `json:"attempt_count"`
	NextAttemptAt time.Time `json:"next_attempt_at"`
}

// eventResponse is the body of GET /v1/events/{id}: the message plus the status
// of each of its deliveries.
type eventResponse struct {
	ID         uuid.UUID        `json:"id"`
	EventType  string           `json:"event_type"`
	Payload    json.RawMessage  `json:"payload"`
	CreatedAt  time.Time        `json:"created_at"`
	Deliveries []deliveryStatus `json:"deliveries"`
}

// attemptResponse is one delivery attempt in a delivery view.
type attemptResponse struct {
	AttemptNo   int       `json:"attempt_no"`
	StatusCode  *int      `json:"status_code"`
	Error       *string   `json:"error"`
	DurationMs  int       `json:"duration_ms"`
	AttemptedAt time.Time `json:"attempted_at"`
}

// deliveryResponse is the body of GET /v1/deliveries/{id}: the delivery plus its
// full attempt history.
type deliveryResponse struct {
	ID             uuid.UUID         `json:"id"`
	MessageID      uuid.UUID         `json:"message_id"`
	EndpointID     uuid.UUID         `json:"endpoint_id"`
	Status         string            `json:"status"`
	AttemptCount   int               `json:"attempt_count"`
	NextAttemptAt  time.Time         `json:"next_attempt_at"`
	LastStatusCode *int              `json:"last_status_code"`
	LastError      *string           `json:"last_error"`
	CreatedAt      time.Time         `json:"created_at"`
	UpdatedAt      time.Time         `json:"updated_at"`
	Attempts       []attemptResponse `json:"attempts"`
}

func toDeliverySummaries(ds []domain.Delivery) []deliverySummary {
	out := make([]deliverySummary, len(ds))
	for i, d := range ds {
		out[i] = deliverySummary{ID: d.ID, EndpointID: d.EndpointID, Status: string(d.Status)}
	}
	return out
}

func toDeliveryStatuses(ds []domain.Delivery) []deliveryStatus {
	out := make([]deliveryStatus, len(ds))
	for i, d := range ds {
		out[i] = deliveryStatus{
			ID:            d.ID,
			EndpointID:    d.EndpointID,
			Status:        string(d.Status),
			AttemptCount:  d.AttemptCount,
			NextAttemptAt: d.NextAttemptAt,
		}
	}
	return out
}

func toAttemptResponses(as []domain.DeliveryAttempt) []attemptResponse {
	out := make([]attemptResponse, len(as))
	for i, a := range as {
		out[i] = attemptResponse{
			AttemptNo:   a.AttemptNo,
			StatusCode:  a.StatusCode,
			Error:       a.Error,
			DurationMs:  a.DurationMs,
			AttemptedAt: a.AttemptedAt,
		}
	}
	return out
}

// ---- validation ------------------------------------------------------------

// validateURL reports an error if raw is not a non-empty absolute http(s) URL.
func validateURL(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return fmt.Errorf("url must not be empty")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("url is not a valid URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("url must use http or https scheme")
	}
	if u.Host == "" {
		return fmt.Errorf("url must include a host")
	}
	return nil
}

// validateEventTypes reports an error if the slice is empty or holds a blank
// entry. Endpoints and events both require at least one meaningful event type.
func validateEventTypes(types []string) error {
	if len(types) == 0 {
		return fmt.Errorf("event_types must contain at least one event type")
	}
	for _, t := range types {
		if strings.TrimSpace(t) == "" {
			return fmt.Errorf("event_types must not contain a blank entry")
		}
	}
	return nil
}
