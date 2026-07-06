package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/c0dem4sters/relay/internal/domain"
)

// createEvent handles POST /v1/events: accept an event, fan it out, and return
// 202 with the event id and the created deliveries. An Idempotency-Key header
// makes the call a safe replay.
func (s *server) createEvent(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := s.authedTenant(w, r)
	if !ok {
		return
	}

	var req createEventRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.EventType) == "" {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "event_type must not be empty")
		return
	}
	if len(req.Payload) == 0 || !json.Valid(req.Payload) {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "payload must be a non-empty JSON value")
		return
	}

	// An empty Idempotency-Key header is treated as absent.
	var idempotencyKey *string
	if k := strings.TrimSpace(r.Header.Get("Idempotency-Key")); k != "" {
		idempotencyKey = &k
	}

	result, err := s.ingest.Accept(r.Context(), tenantID, req.EventType, req.Payload, idempotencyKey)
	if err != nil {
		s.internalError(w, "accept event", err)
		return
	}

	writeJSON(w, s.logger, http.StatusAccepted, createEventResponse{
		EventID:    result.Message.ID,
		Deliveries: toDeliverySummaries(result.Deliveries),
	})
}

// getEvent handles GET /v1/events/{id}: the message plus its deliveries'
// statuses, tenant-scoped with the IDOR guard.
func (s *server) getEvent(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := s.authedTenant(w, r)
	if !ok {
		return
	}
	id, ok := parseIDParam(w, r)
	if !ok {
		return
	}

	msg, err := s.messages.GetByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			writeError(w, http.StatusNotFound, codeNotFound, "event not found")
			return
		}
		s.internalError(w, "get event", err)
		return
	}
	// IDOR guard: a message owned by another tenant is reported as not found.
	if msg.TenantID != tenantID {
		writeError(w, http.StatusNotFound, codeNotFound, "event not found")
		return
	}

	deliveries, err := s.deliveries.ListByMessage(r.Context(), msg.ID)
	if err != nil {
		s.internalError(w, "list event deliveries", err)
		return
	}

	writeJSON(w, s.logger, http.StatusOK, eventResponse{
		ID:         msg.ID,
		EventType:  msg.EventType,
		Payload:    msg.Payload,
		CreatedAt:  msg.CreatedAt,
		Deliveries: toDeliveryStatuses(deliveries),
	})
}

// getDelivery handles GET /v1/deliveries/{id}: the delivery plus its attempt
// history, tenant-scoped with the IDOR guard.
func (s *server) getDelivery(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := s.authedTenant(w, r)
	if !ok {
		return
	}
	id, ok := parseIDParam(w, r)
	if !ok {
		return
	}

	del, err := s.deliveries.GetByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			writeError(w, http.StatusNotFound, codeNotFound, "delivery not found")
			return
		}
		s.internalError(w, "get delivery", err)
		return
	}

	// A delivery has no tenant_id of its own; ownership is resolved through its
	// message. Any mismatch (or a missing message) is reported as 404.
	msg, err := s.messages.GetByID(r.Context(), del.MessageID)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			writeError(w, http.StatusNotFound, codeNotFound, "delivery not found")
			return
		}
		s.internalError(w, "get delivery message", err)
		return
	}
	if msg.TenantID != tenantID {
		writeError(w, http.StatusNotFound, codeNotFound, "delivery not found")
		return
	}

	attempts, err := s.deliveries.ListAttempts(r.Context(), del.ID)
	if err != nil {
		s.internalError(w, "list delivery attempts", err)
		return
	}

	writeJSON(w, s.logger, http.StatusOK, deliveryResponse{
		ID:             del.ID,
		MessageID:      del.MessageID,
		EndpointID:     del.EndpointID,
		Status:         string(del.Status),
		AttemptCount:   del.AttemptCount,
		NextAttemptAt:  del.NextAttemptAt,
		LastStatusCode: del.LastStatusCode,
		LastError:      del.LastError,
		CreatedAt:      del.CreatedAt,
		UpdatedAt:      del.UpdatedAt,
		Attempts:       toAttemptResponses(attempts),
	})
}
