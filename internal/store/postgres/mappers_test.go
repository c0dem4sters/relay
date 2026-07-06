package postgres

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/c0dem4sters/relay/internal/domain"
	"github.com/c0dem4sters/relay/internal/store/postgres/sqlcgen"
)

func TestInt32PtrToIntPtr(t *testing.T) {
	if got := int32PtrToIntPtr(nil); got != nil {
		t.Errorf("int32PtrToIntPtr(nil) = %v, want nil", got)
	}
	v := int32(503)
	got := int32PtrToIntPtr(&v)
	if got == nil || *got != 503 {
		t.Errorf("int32PtrToIntPtr(&503) = %v, want *int(503)", got)
	}
}

func TestIntPtrToInt32Ptr(t *testing.T) {
	if got := intPtrToInt32Ptr(nil); got != nil {
		t.Errorf("intPtrToInt32Ptr(nil) = %v, want nil", got)
	}
	v := 429
	got := intPtrToInt32Ptr(&v)
	if got == nil || *got != 429 {
		t.Errorf("intPtrToInt32Ptr(&429) = %v, want *int32(429)", got)
	}
}

func TestEndpointToDomain(t *testing.T) {
	id, tenantID := uuid.New(), uuid.New()
	now := time.Now()
	row := sqlcgen.Endpoint{
		ID:         id,
		TenantID:   tenantID,
		Url:        "https://example.test/hook",
		Secret:     "shh",
		EventTypes: []string{"order.paid", "order.refunded"},
		IsActive:   true,
		CreatedAt:  now,
	}

	got := endpointToDomain(row)

	if got.ID != id || got.TenantID != tenantID {
		t.Errorf("ids not mapped: %+v", got)
	}
	if got.URL != "https://example.test/hook" {
		t.Errorf("URL = %q, want the sqlc Url value", got.URL)
	}
	if got.Secret != "shh" || !got.IsActive || !got.CreatedAt.Equal(now) {
		t.Errorf("scalar fields not mapped: %+v", got)
	}
	if len(got.EventTypes) != 2 || got.EventTypes[0] != "order.paid" {
		t.Errorf("EventTypes = %v, want the two source types", got.EventTypes)
	}
}

func TestMessageToDomain(t *testing.T) {
	key := "idem-1"
	row := sqlcgen.Message{
		ID:             uuid.New(),
		TenantID:       uuid.New(),
		EventType:      "order.paid",
		Payload:        []byte(`{"amount":100}`),
		IdempotencyKey: &key,
		CreatedAt:      time.Now(),
	}

	got := messageToDomain(row)

	if string(got.Payload) != `{"amount":100}` {
		t.Errorf("Payload = %s, want the source jsonb bytes", got.Payload)
	}
	if got.IdempotencyKey == nil || *got.IdempotencyKey != "idem-1" {
		t.Errorf("IdempotencyKey = %v, want *string(idem-1)", got.IdempotencyKey)
	}

	// A nil idempotency key (unkeyed event) must map straight through as nil.
	row.IdempotencyKey = nil
	if got := messageToDomain(row); got.IdempotencyKey != nil {
		t.Errorf("nil IdempotencyKey mapped to %v, want nil", got.IdempotencyKey)
	}
}

func TestDeliveryToDomain(t *testing.T) {
	code := int32(500)
	msg := "boom"
	token := uuid.New()
	row := sqlcgen.Delivery{
		ID:             uuid.New(),
		MessageID:      uuid.New(),
		EndpointID:     uuid.New(),
		Status:         "in_flight",
		AttemptCount:   3,
		NextAttemptAt:  time.Now(),
		LastStatusCode: &code,
		LastError:      &msg,
		CreatedAt:      time.Now(),
		UpdatedAt:      time.Now(),
		ClaimToken:     pgtype.UUID{Bytes: token, Valid: true},
	}

	got := deliveryToDomain(row)

	if got.Status != domain.DeliveryInFlight {
		t.Errorf("Status = %q, want %q", got.Status, domain.DeliveryInFlight)
	}
	if got.AttemptCount != 3 {
		t.Errorf("AttemptCount = %d, want 3", got.AttemptCount)
	}
	if got.LastStatusCode == nil || *got.LastStatusCode != 500 {
		t.Errorf("LastStatusCode = %v, want *int(500)", got.LastStatusCode)
	}
	if got.LastError == nil || *got.LastError != "boom" {
		t.Errorf("LastError = %v, want *string(boom)", got.LastError)
	}
	if got.ClaimToken != token {
		t.Errorf("ClaimToken = %s, want %s", got.ClaimToken, token)
	}

	// A fresh delivery has no status code / error / claim token yet: all must map
	// to nil / uuid.Nil.
	row.LastStatusCode, row.LastError = nil, nil
	row.ClaimToken = pgtype.UUID{} // NULL
	if got := deliveryToDomain(row); got.LastStatusCode != nil || got.LastError != nil {
		t.Errorf("nil result fields mapped to non-nil: %+v", got)
	}
	if got := deliveryToDomain(row); got.ClaimToken != uuid.Nil {
		t.Errorf("NULL claim_token mapped to %s, want uuid.Nil", got.ClaimToken)
	}
}

func TestDispatchToDomain(t *testing.T) {
	row := sqlcgen.GetDeliveryDispatchRow{
		EndpointUrl:      "https://x.test/hook",
		EndpointSecret:   "s3cr3t",
		EndpointIsActive: true,
		EndpointDeleted:  false,
		EventType:        "order.paid",
		Payload:          []byte(`{"a":1}`),
	}
	got := dispatchToDomain(row)
	if got.EndpointURL != "https://x.test/hook" || got.EndpointSecret != "s3cr3t" {
		t.Errorf("url/secret mismapped: %+v", got)
	}
	if !got.EndpointActive || got.EndpointDeleted {
		t.Errorf("active/deleted mismapped: %+v", got)
	}
	if got.EventType != "order.paid" || string(got.Payload) != `{"a":1}` {
		t.Errorf("event/payload mismapped: %+v", got)
	}
}

func TestUUIDPgRoundtrip(t *testing.T) {
	id := uuid.New()
	if got := pgToUUID(uuidToPg(id)); got != id {
		t.Errorf("roundtrip: got %s, want %s", got, id)
	}
	if got := pgToUUID(pgtype.UUID{}); got != uuid.Nil {
		t.Errorf("NULL pg uuid: got %s, want uuid.Nil", got)
	}
}

func TestDeliveryAttemptToDomain(t *testing.T) {
	code := int32(200)
	row := sqlcgen.DeliveryAttempt{
		ID:          uuid.New(),
		DeliveryID:  uuid.New(),
		AttemptNo:   1,
		StatusCode:  &code,
		Error:       nil,
		DurationMs:  42,
		AttemptedAt: time.Now(),
	}

	got := deliveryAttemptToDomain(row)

	if got.AttemptNo != 1 || got.DurationMs != 42 {
		t.Errorf("ints not mapped: %+v", got)
	}
	if got.StatusCode == nil || *got.StatusCode != 200 {
		t.Errorf("StatusCode = %v, want *int(200)", got.StatusCode)
	}
	if got.Error != nil {
		t.Errorf("Error = %v, want nil", got.Error)
	}
}
