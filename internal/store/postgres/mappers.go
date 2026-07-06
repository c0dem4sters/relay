package postgres

import (
	"encoding/json"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/c0dem4sters/relay/internal/domain"
	"github.com/c0dem4sters/relay/internal/store/postgres/sqlcgen"
)

// uuidToPg wraps a domain uuid.UUID as a valid pgtype.UUID for query parameters
// (the nullable claim_token column emits pgtype.UUID). A zero uuid is still sent
// as a valid, non-NULL value -- callers pass a real claim token, never Nil.
func uuidToPg(id uuid.UUID) pgtype.UUID {
	return pgtype.UUID{Bytes: id, Valid: true}
}

// pgToUUID unwraps a nullable pgtype.UUID into a domain uuid.UUID, mapping SQL
// NULL (an unclaimed row's claim_token) to uuid.Nil.
func pgToUUID(p pgtype.UUID) uuid.UUID {
	if !p.Valid {
		return uuid.Nil
	}
	return uuid.UUID(p.Bytes)
}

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
		ClaimToken:     pgToUUID(d.ClaimToken),
	}
}

func deliveriesToDomain(rows []sqlcgen.Delivery) []domain.Delivery {
	out := make([]domain.Delivery, len(rows))
	for i, d := range rows {
		out[i] = deliveryToDomain(d)
	}
	return out
}

func dispatchToDomain(r sqlcgen.GetDeliveryDispatchRow) domain.DeliveryDispatch {
	return domain.DeliveryDispatch{
		EndpointURL:     r.EndpointUrl,
		EndpointSecret:  r.EndpointSecret,
		EndpointActive:  r.EndpointIsActive,
		EndpointDeleted: r.EndpointDeleted,
		EventType:       r.EventType,
		Payload:         json.RawMessage(r.Payload),
	}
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
