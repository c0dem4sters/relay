package httpapi_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/c0dem4sters/relay/internal/domain"
	"github.com/c0dem4sters/relay/internal/httpapi"
	"github.com/c0dem4sters/relay/internal/ingest"
)

// These tests exercise the HTTP layer's error and validation branches with
// in-memory fakes (no database), so they run everywhere and keep the auth/500,
// decode, IDOR, and validation paths covered independent of Docker.

var errBoom = errors.New("boom")

// unitTenant is the tenant the default fake API key authenticates as.
var unitTenant = uuid.New()

// newUnitHarness builds a router over the given (possibly failing) fakes and
// returns a bare harness able to issue requests. authKeys defaults to a fake
// that authenticates any bearer token as unitTenant.
func newUnitHarness(t *testing.T, deps httpapi.Deps) *harness {
	t.Helper()
	if deps.Logger == nil {
		deps.Logger = slog.New(slog.NewJSONHandler(io.Discard, nil))
	}
	if deps.APIKeys == nil {
		deps.APIKeys = fakeAPIKeys{key: domain.APIKey{ID: uuid.New(), TenantID: unitTenant}}
	}
	if deps.Ingest == nil {
		deps.Ingest = ingest.NewService(deps.Messages, deps.Endpoints, deps.Deliveries)
	}
	srv := httptest.NewServer(httpapi.NewRouter(deps))
	t.Cleanup(srv.Close)
	return &harness{baseURL: srv.URL, client: srv.Client()}
}

const anyKey = "any-token"

func TestUnit_AuthRepoErrorIs500(t *testing.T) {
	h := newUnitHarness(t, httpapi.Deps{APIKeys: fakeAPIKeys{err: errBoom}})
	res, body := h.json(t, http.MethodGet, "/v1/endpoints", anyKey, "", nil)
	if res.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (body: %s)", res.StatusCode, body)
	}
	if errCode(t, body) != "internal" {
		t.Fatalf("code = %q, want internal", errCode(t, body))
	}
}

func TestUnit_BearerSchemeIsCaseInsensitive(t *testing.T) {
	// The auth scheme is case-insensitive per RFC 7235/6750; a lowercase
	// "bearer <valid key>" must authenticate. The fake key accepts any token.
	h := newUnitHarness(t, httpapi.Deps{Endpoints: &fakeEndpoints{}})
	res, body := h.raw(t, http.MethodGet, "/v1/endpoints", nil, map[string]string{
		"Authorization": "bearer " + anyKey,
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("lowercase bearer scheme = %d, want 200 (body: %s)", res.StatusCode, body)
	}
}

func TestUnit_OversizedBodyIs413(t *testing.T) {
	h := newUnitHarness(t, httpapi.Deps{})
	// A body over the 1 MiB cap must surface as 413, not a misleading 400.
	body := append([]byte(`{"filler":"`), bytes.Repeat([]byte("a"), (1<<20)+1024)...)
	body = append(body, []byte(`"}`)...)
	res, respBody := h.raw(t, http.MethodPost, "/v1/endpoints", body, map[string]string{
		"Authorization": "Bearer " + anyKey,
		"Content-Type":  "application/json",
	})
	if res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body = %d, want 413 (body: %s)", res.StatusCode, respBody)
	}
	if errCode(t, respBody) != "payload_too_large" {
		t.Fatalf("code = %q, want payload_too_large", errCode(t, respBody))
	}
}

func TestUnit_ListEndpointsRepoErrorIs500(t *testing.T) {
	h := newUnitHarness(t, httpapi.Deps{
		Endpoints: &fakeEndpoints{listFn: func(uuid.UUID) ([]domain.Endpoint, error) { return nil, errBoom }},
	})
	res, body := h.json(t, http.MethodGet, "/v1/endpoints", anyKey, "", nil)
	if res.StatusCode != http.StatusInternalServerError || errCode(t, body) != "internal" {
		t.Fatalf("status/code = %d/%s, want 500/internal", res.StatusCode, body)
	}
}

func TestUnit_UnknownRouteIs404JSON(t *testing.T) {
	h := newUnitHarness(t, httpapi.Deps{})
	res, body := h.raw(t, http.MethodGet, "/nope", nil, nil)
	if res.StatusCode != http.StatusNotFound || errCode(t, body) != "not_found" {
		t.Fatalf("status/code = %d/%s, want 404/not_found", res.StatusCode, body)
	}
}

func TestUnit_BadUUIDIs404(t *testing.T) {
	h := newUnitHarness(t, httpapi.Deps{})
	res, body := h.json(t, http.MethodGet, "/v1/endpoints/not-a-uuid", anyKey, "", nil)
	if res.StatusCode != http.StatusNotFound || errCode(t, body) != "not_found" {
		t.Fatalf("status/code = %d/%s, want 404/not_found", res.StatusCode, body)
	}
}

func TestUnit_DecodeErrors(t *testing.T) {
	h := newUnitHarness(t, httpapi.Deps{})
	// Malformed JSON.
	res, body := h.raw(t, http.MethodPost, "/v1/endpoints", []byte("{"), map[string]string{
		"Authorization": "Bearer " + anyKey, "Content-Type": "application/json",
	})
	if res.StatusCode != http.StatusBadRequest || errCode(t, body) != "invalid_request" {
		t.Fatalf("malformed body: %d/%s, want 400/invalid_request", res.StatusCode, body)
	}
	// Two JSON values in one body.
	res, body = h.raw(t, http.MethodPost, "/v1/endpoints", []byte(`{}{}`), map[string]string{
		"Authorization": "Bearer " + anyKey, "Content-Type": "application/json",
	})
	if res.StatusCode != http.StatusBadRequest || errCode(t, body) != "invalid_request" {
		t.Fatalf("double object: %d/%s, want 400/invalid_request", res.StatusCode, body)
	}
}

func TestUnit_EndpointValidation(t *testing.T) {
	h := newUnitHarness(t, httpapi.Deps{})
	cases := []map[string]any{
		{"url": "", "event_types": []string{"x"}},                  // empty url
		{"url": "ftp://x.test/h", "event_types": []string{"x"}},    // bad scheme
		{"url": "https:///path", "event_types": []string{"x"}},     // no host
		{"url": "https://ok.test/h", "event_types": []string{}},    // no event types
		{"url": "https://ok.test/h", "event_types": []string{" "}}, // blank event type
	}
	for _, c := range cases {
		res, body := h.json(t, http.MethodPost, "/v1/endpoints", anyKey, "", c)
		if res.StatusCode != http.StatusBadRequest || errCode(t, body) != "invalid_request" {
			t.Fatalf("input %v: %d/%s, want 400/invalid_request", c, res.StatusCode, body)
		}
	}
}

func TestUnit_PatchValidationAndNotFound(t *testing.T) {
	owned := domain.Endpoint{ID: uuid.New(), TenantID: unitTenant, URL: "https://ok.test/h", EventTypes: []string{"x"}, IsActive: true}
	h := newUnitHarness(t, httpapi.Deps{
		Endpoints: &fakeEndpoints{getFn: func(id uuid.UUID) (domain.Endpoint, error) {
			if id == owned.ID {
				return owned, nil
			}
			return domain.Endpoint{}, domain.ErrNotFound
		}},
	})
	// Patch with an invalid resulting url → 400.
	res, body := h.json(t, http.MethodPatch, "/v1/endpoints/"+owned.ID.String(), anyKey, "", map[string]any{"url": "bad"})
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("patch bad url = %d, want 400 (body: %s)", res.StatusCode, body)
	}
	// Patch a missing endpoint → 404.
	res, _ = h.json(t, http.MethodPatch, "/v1/endpoints/"+uuid.NewString(), anyKey, "", map[string]any{"url": "https://n.test/h"})
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("patch missing = %d, want 404", res.StatusCode)
	}
}

func TestUnit_EventValidation(t *testing.T) {
	h := newUnitHarness(t, httpapi.Deps{})
	cases := []struct {
		name string
		body map[string]any
	}{
		{"missing event_type", map[string]any{"payload": map[string]any{"a": 1}}},
		{"blank event_type", map[string]any{"event_type": "  ", "payload": map[string]any{"a": 1}}},
		{"missing payload", map[string]any{"event_type": "order.paid"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, body := h.json(t, http.MethodPost, "/v1/events", anyKey, "", c.body)
			if res.StatusCode != http.StatusBadRequest || errCode(t, body) != "invalid_request" {
				t.Fatalf("%s: %d/%s, want 400/invalid_request", c.name, res.StatusCode, body)
			}
		})
	}
}

func TestUnit_GetDeliveryMessageOwnershipMismatchIs404(t *testing.T) {
	del := domain.Delivery{ID: uuid.New(), MessageID: uuid.New(), EndpointID: uuid.New(), Status: domain.DeliveryPending}
	h := newUnitHarness(t, httpapi.Deps{
		Deliveries: &fakeDeliveries{getFn: func(uuid.UUID) (domain.Delivery, error) { return del, nil }},
		// The delivery's message belongs to a *different* tenant.
		Messages: &fakeMessages{getFn: func(uuid.UUID) (domain.Message, error) {
			return domain.Message{ID: del.MessageID, TenantID: uuid.New()}, nil
		}},
	})
	res, body := h.json(t, http.MethodGet, "/v1/deliveries/"+del.ID.String(), anyKey, "", nil)
	if res.StatusCode != http.StatusNotFound || errCode(t, body) != "not_found" {
		t.Fatalf("cross-tenant delivery = %d/%s, want 404/not_found", res.StatusCode, body)
	}
}

// ---- configurable fakes ----------------------------------------------------

type fakeAPIKeys struct {
	key domain.APIKey
	err error
}

func (f fakeAPIKeys) Create(context.Context, domain.APIKey) (domain.APIKey, error) {
	return f.key, nil
}
func (f fakeAPIKeys) GetByHash(context.Context, string) (domain.APIKey, error) {
	return f.key, f.err
}

type fakeEndpoints struct {
	getFn    func(uuid.UUID) (domain.Endpoint, error)
	listFn   func(uuid.UUID) ([]domain.Endpoint, error)
	createFn func(domain.Endpoint) (domain.Endpoint, error)
	updateFn func(domain.Endpoint) (domain.Endpoint, error)
	deleteFn func(uuid.UUID) error
}

func (f *fakeEndpoints) Create(_ context.Context, e domain.Endpoint) (domain.Endpoint, error) {
	if f.createFn != nil {
		return f.createFn(e)
	}
	e.ID = uuid.New()
	return e, nil
}
func (f *fakeEndpoints) GetByID(_ context.Context, id uuid.UUID) (domain.Endpoint, error) {
	if f.getFn != nil {
		return f.getFn(id)
	}
	return domain.Endpoint{}, domain.ErrNotFound
}
func (f *fakeEndpoints) ListByTenant(_ context.Context, id uuid.UUID) ([]domain.Endpoint, error) {
	if f.listFn != nil {
		return f.listFn(id)
	}
	return []domain.Endpoint{}, nil
}
func (f *fakeEndpoints) Update(_ context.Context, e domain.Endpoint) (domain.Endpoint, error) {
	if f.updateFn != nil {
		return f.updateFn(e)
	}
	return e, nil
}
func (f *fakeEndpoints) Delete(_ context.Context, id uuid.UUID) error {
	if f.deleteFn != nil {
		return f.deleteFn(id)
	}
	return nil
}

type fakeMessages struct {
	getFn func(uuid.UUID) (domain.Message, error)
}

func (f *fakeMessages) Create(_ context.Context, m domain.Message) (domain.Message, error) {
	m.ID = uuid.New()
	return m, nil
}
func (f *fakeMessages) GetByID(_ context.Context, id uuid.UUID) (domain.Message, error) {
	if f.getFn != nil {
		return f.getFn(id)
	}
	return domain.Message{}, domain.ErrNotFound
}
func (f *fakeMessages) GetByIdempotencyKey(context.Context, uuid.UUID, string) (domain.Message, error) {
	return domain.Message{}, domain.ErrNotFound
}

type fakeDeliveries struct {
	getFn func(uuid.UUID) (domain.Delivery, error)
}

func (f *fakeDeliveries) Create(_ context.Context, d domain.Delivery) (domain.Delivery, error) {
	d.ID = uuid.New()
	return d, nil
}
func (f *fakeDeliveries) GetByID(_ context.Context, id uuid.UUID) (domain.Delivery, error) {
	if f.getFn != nil {
		return f.getFn(id)
	}
	return domain.Delivery{}, domain.ErrNotFound
}
func (f *fakeDeliveries) ListDue(context.Context, int) ([]domain.Delivery, error) { return nil, nil }
func (f *fakeDeliveries) ListByMessage(context.Context, uuid.UUID) ([]domain.Delivery, error) {
	return []domain.Delivery{}, nil
}
func (f *fakeDeliveries) RecordAttempt(context.Context, domain.DeliveryAttempt) (domain.DeliveryAttempt, error) {
	return domain.DeliveryAttempt{}, nil
}
func (f *fakeDeliveries) ListAttempts(context.Context, uuid.UUID) ([]domain.DeliveryAttempt, error) {
	return []domain.DeliveryAttempt{}, nil
}
