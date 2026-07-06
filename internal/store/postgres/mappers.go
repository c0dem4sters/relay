package postgres

import (
	"encoding/json"

	"github.com/c0dem4sters/relay/internal/domain"
	"github.com/c0dem4sters/relay/internal/store/postgres/sqlcgen"
)

// The mappers below are the whole reason this package exists: they translate the
// generated sqlcgen row structs (int32, []byte, *int32, plain status string)
// into the domain's own vocabulary (int, json.RawMessage, *int, DeliveryStatus)
// and back. They are pure functions and unit-tested without a database.

// int32PtrToIntPtr converts a nullable int32 (as sqlc emits it) to a nullable
// int for the domain, preserving nil.
func int32PtrToIntPtr(p *int32) *int {
	if p == nil {
		return nil
	}
	v := int(*p)
	return &v
}

// intPtrToInt32Ptr is the inverse of int32PtrToIntPtr, for query parameters.
func intPtrToInt32Ptr(p *int) *int32 {
	if p == nil {
		return nil
	}
	v := int32(*p)
	return &v
}

func tenantToDomain(t sqlcgen.Tenant) domain.Tenant {
	return domain.Tenant{
		ID:        t.ID,
		Name:      t.Name,
		CreatedAt: t.CreatedAt,
	}
}

func apiKeyToDomain(k sqlcgen.ApiKey) domain.APIKey {
	return domain.APIKey{
		ID:        k.ID,
		TenantID:  k.TenantID,
		KeyHash:   k.KeyHash,
		CreatedAt: k.CreatedAt,
	}
}

func endpointToDomain(e sqlcgen.Endpoint) domain.Endpoint {
	return domain.Endpoint{
		ID:         e.ID,
		TenantID:   e.TenantID,
		URL:        e.Url,
		Secret:     e.Secret,
		EventTypes: e.EventTypes,
		IsActive:   e.IsActive,
		CreatedAt:  e.CreatedAt,
	}
}

func endpointsToDomain(rows []sqlcgen.Endpoint) []domain.Endpoint {
	out := make([]domain.Endpoint, len(rows))
	for i, e := range rows {
		out[i] = endpointToDomain(e)
	}
	return out
}

func messageToDomain(m sqlcgen.Message) domain.Message {
	return domain.Message{
		ID:             m.ID,
		TenantID:       m.TenantID,
		EventType:      m.EventType,
		Payload:        json.RawMessage(m.Payload),
		IdempotencyKey: m.IdempotencyKey,
		CreatedAt:      m.CreatedAt,
	}
}

func deliveryToDomain(d sqlcgen.Delivery) domain.Delivery {
	return domain.Delivery{
		ID:             d.ID,
		MessageID:      d.MessageID,
		EndpointID:     d.EndpointID,
		Status:         domain.DeliveryStatus(d.Status),
		AttemptCount:   int(d.AttemptCount),
		NextAttemptAt:  d.NextAttemptAt,
		LastStatusCode: int32PtrToIntPtr(d.LastStatusCode),
		LastError:      d.LastError,
		CreatedAt:      d.CreatedAt,
		UpdatedAt:      d.UpdatedAt,
	}
}

func deliveriesToDomain(rows []sqlcgen.Delivery) []domain.Delivery {
	out := make([]domain.Delivery, len(rows))
	for i, d := range rows {
		out[i] = deliveryToDomain(d)
	}
	return out
}

func deliveryAttemptToDomain(a sqlcgen.DeliveryAttempt) domain.DeliveryAttempt {
	return domain.DeliveryAttempt{
		ID:          a.ID,
		DeliveryID:  a.DeliveryID,
		AttemptNo:   int(a.AttemptNo),
		StatusCode:  int32PtrToIntPtr(a.StatusCode),
		Error:       a.Error,
		DurationMs:  int(a.DurationMs),
		AttemptedAt: a.AttemptedAt,
	}
}

func deliveryAttemptsToDomain(rows []sqlcgen.DeliveryAttempt) []domain.DeliveryAttempt {
	out := make([]domain.DeliveryAttempt, len(rows))
	for i, a := range rows {
		out[i] = deliveryAttemptToDomain(a)
	}
	return out
}
