package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"

	"github.com/c0dem4sters/relay/internal/domain"
)

// createEndpoint handles POST /v1/endpoints.
func (s *server) createEndpoint(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := s.authedTenant(w, r)
	if !ok {
		return
	}

	var req createEndpointRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := validateURL(req.URL); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}
	if err := validateEventTypes(req.EventTypes); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}

	// The signing secret is server-generated when the client omits one, so a
	// tenant never has to invent key material for HMAC verification.
	secret := req.Secret
	if secret == "" {
		var err error
		if secret, err = generateSecret(); err != nil {
			s.logger.Error("generate endpoint secret", "error", err)
			writeError(w, http.StatusInternalServerError, codeInternal, "internal error")
			return
		}
	}

	isActive := true
	if req.IsActive != nil {
		isActive = *req.IsActive
	}

	ep, err := s.endpoints.Create(r.Context(), domain.Endpoint{
		TenantID:   tenantID,
		URL:        req.URL,
		Secret:     secret,
		EventTypes: req.EventTypes,
		IsActive:   isActive,
	})
	if err != nil {
		s.internalError(w, "create endpoint", err)
		return
	}
	writeJSON(w, s.logger, http.StatusCreated, toEndpointResponse(ep))
}

// listEndpoints handles GET /v1/endpoints (the authed tenant's endpoints only).
func (s *server) listEndpoints(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := s.authedTenant(w, r)
	if !ok {
		return
	}
	eps, err := s.endpoints.ListByTenant(r.Context(), tenantID)
	if err != nil {
		s.internalError(w, "list endpoints", err)
		return
	}
	out := make([]endpointResponse, len(eps))
	for i, e := range eps {
		out[i] = toEndpointResponse(e)
	}
	writeJSON(w, s.logger, http.StatusOK, out)
}

// getEndpoint handles GET /v1/endpoints/{id}, tenant-scoped.
func (s *server) getEndpoint(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := s.authedTenant(w, r)
	if !ok {
		return
	}
	id, ok := parseIDParam(w, r)
	if !ok {
		return
	}
	ep, ok := s.loadOwnedEndpoint(w, r, id, tenantID)
	if !ok {
		return
	}
	writeJSON(w, s.logger, http.StatusOK, toEndpointResponse(ep))
}

// patchEndpoint handles PATCH /v1/endpoints/{id}: url / event_types / is_active.
func (s *server) patchEndpoint(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := s.authedTenant(w, r)
	if !ok {
		return
	}
	id, ok := parseIDParam(w, r)
	if !ok {
		return
	}
	ep, ok := s.loadOwnedEndpoint(w, r, id, tenantID)
	if !ok {
		return
	}

	var req patchEndpointRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.URL != nil {
		ep.URL = *req.URL
	}
	if req.EventTypes != nil {
		ep.EventTypes = *req.EventTypes
	}
	if req.IsActive != nil {
		ep.IsActive = *req.IsActive
	}

	// Validate the resulting state so a PATCH can never leave an endpoint invalid.
	if err := validateURL(ep.URL); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}
	if err := validateEventTypes(ep.EventTypes); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}

	updated, err := s.endpoints.Update(r.Context(), ep)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			// Raced with a delete: treat as not found.
			writeError(w, http.StatusNotFound, codeNotFound, "endpoint not found")
			return
		}
		s.internalError(w, "update endpoint", err)
		return
	}
	writeJSON(w, s.logger, http.StatusOK, toEndpointResponse(updated))
}

// deleteEndpoint handles DELETE /v1/endpoints/{id} (soft delete), tenant-scoped.
func (s *server) deleteEndpoint(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := s.authedTenant(w, r)
	if !ok {
		return
	}
	id, ok := parseIDParam(w, r)
	if !ok {
		return
	}
	// Ownership is enforced before deletion so a tenant can never delete another's
	// endpoint by guessing its id.
	if _, ok := s.loadOwnedEndpoint(w, r, id, tenantID); !ok {
		return
	}
	if err := s.endpoints.Delete(r.Context(), id); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			writeError(w, http.StatusNotFound, codeNotFound, "endpoint not found")
			return
		}
		s.internalError(w, "delete endpoint", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// loadOwnedEndpoint fetches an endpoint by id and enforces the IDOR guard: a
// missing endpoint, or one owned by a different tenant, is reported as 404 (not
// 403) so existence is never leaked across tenants. Returns false after writing
// the response when the caller must stop.
func (s *server) loadOwnedEndpoint(w http.ResponseWriter, r *http.Request, id, tenantID uuid.UUID) (domain.Endpoint, bool) {
	ep, err := s.endpoints.GetByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			writeError(w, http.StatusNotFound, codeNotFound, "endpoint not found")
			return domain.Endpoint{}, false
		}
		s.internalError(w, "get endpoint", err)
		return domain.Endpoint{}, false
	}
	if ep.TenantID != tenantID {
		writeError(w, http.StatusNotFound, codeNotFound, "endpoint not found")
		return domain.Endpoint{}, false
	}
	return ep, true
}

// internalError logs the underlying cause and returns a generic 500 so internal
// details never leak to the client.
func (s *server) internalError(w http.ResponseWriter, op string, err error) {
	s.logger.Error(op, "error", err)
	writeError(w, http.StatusInternalServerError, codeInternal, "internal error")
}

// generateSecret returns a random 32-byte secret, hex-encoded with a whsec_
// prefix, for signing outgoing webhooks (used from a later increment).
func generateSecret() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("read random: %w", err)
	}
	return "whsec_" + hex.EncodeToString(buf), nil
}
