package ingest_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/c0dem4sters/relay/internal/domain"
	"github.com/c0dem4sters/relay/internal/ingest"
)

// The tests here drive ingest.Service against in-memory fakes (no database), so
// they pin the fan-out and idempotency contract as pure logic.

func TestAccept_FanOutFiltersInactiveAndNonMatching(t *testing.T) {
	tenant := uuid.New()
	msgs := newFakeMessages()
	dels := newFakeDeliveries()

	match := domain.Endpoint{ID: uuid.New(), TenantID: tenant, IsActive: true, EventTypes: []string{"order.paid"}}
	otherType := domain.Endpoint{ID: uuid.New(), TenantID: tenant, IsActive: true, EventTypes: []string{"order.refunded"}}
	inactive := domain.Endpoint{ID: uuid.New(), TenantID: tenant, IsActive: false, EventTypes: []string{"order.paid"}}
	multi := domain.Endpoint{ID: uuid.New(), TenantID: tenant, IsActive: true, EventTypes: []string{"a", "order.paid", "b"}}
	eps := &fakeEndpoints{byTenant: map[uuid.UUID][]domain.Endpoint{
		tenant: {match, otherType, inactive, multi},
	}}

	svc := ingest.NewService(msgs, eps, dels)
	res, err := svc.Accept(context.Background(), tenant, "order.paid", json.RawMessage(`{"k":1}`), nil)
	if err != nil {
		t.Fatalf("Accept: %v", err)
	}
	if res.Replayed {
		t.Fatal("first submission should not be a replay")
	}
	if len(res.Deliveries) != 2 {
		t.Fatalf("want 2 deliveries (match + multi), got %d: %+v", len(res.Deliveries), res.Deliveries)
	}
	got := map[uuid.UUID]bool{}
	for _, d := range res.Deliveries {
		got[d.EndpointID] = true
		if d.MessageID != res.Message.ID {
			t.Errorf("delivery %s not linked to the created message", d.ID)
		}
	}
	if !got[match.ID] || !got[multi.ID] {
		t.Fatalf("fan-out picked the wrong endpoints: %+v", got)
	}
	if got[otherType.ID] || got[inactive.ID] {
		t.Fatal("fan-out must skip non-matching and inactive endpoints")
	}
}

func TestAccept_NoMatchingEndpointsCreatesMessageWithNoDeliveries(t *testing.T) {
	tenant := uuid.New()
	eps := &fakeEndpoints{byTenant: map[uuid.UUID][]domain.Endpoint{tenant: nil}}
	svc := ingest.NewService(newFakeMessages(), eps, newFakeDeliveries())

	res, err := svc.Accept(context.Background(), tenant, "order.paid", json.RawMessage(`{}`), nil)
	if err != nil {
		t.Fatalf("Accept: %v", err)
	}
	if res.Message.ID == uuid.Nil {
		t.Fatal("message should still be created even with no endpoints")
	}
	if len(res.Deliveries) != 0 {
		t.Fatalf("want 0 deliveries, got %d", len(res.Deliveries))
	}
}

func TestAccept_IdempotentReplayReturnsExistingWithoutDuplicate(t *testing.T) {
	tenant := uuid.New()
	msgs := newFakeMessages()
	dels := newFakeDeliveries()
	ep := domain.Endpoint{ID: uuid.New(), TenantID: tenant, IsActive: true, EventTypes: []string{"order.paid"}}
	eps := &fakeEndpoints{byTenant: map[uuid.UUID][]domain.Endpoint{tenant: {ep}}}
	svc := ingest.NewService(msgs, eps, dels)

	key := "idem-1"
	first, err := svc.Accept(context.Background(), tenant, "order.paid", json.RawMessage(`{"n":1}`), &key)
	if err != nil {
		t.Fatalf("first Accept: %v", err)
	}
	if len(first.Deliveries) != 1 {
		t.Fatalf("first submission should fan out one delivery, got %d", len(first.Deliveries))
	}

	second, err := svc.Accept(context.Background(), tenant, "order.paid", json.RawMessage(`{"n":2}`), &key)
	if err != nil {
		t.Fatalf("second Accept: %v", err)
	}
	if !second.Replayed {
		t.Fatal("second submission with same key must be a replay")
	}
	if second.Message.ID != first.Message.ID {
		t.Fatalf("replay returned a different message: %s != %s", second.Message.ID, first.Message.ID)
	}
	if msgs.count() != 1 {
		t.Fatalf("replay must not create a second message, have %d", msgs.count())
	}
	if len(second.Deliveries) != 1 || second.Deliveries[0].ID != first.Deliveries[0].ID {
		t.Fatalf("replay should return the original deliveries: %+v", second.Deliveries)
	}
}

func TestAccept_DuplicateRaceReplays(t *testing.T) {
	tenant := uuid.New()
	msgs := newFakeMessages()
	dels := newFakeDeliveries()
	eps := &fakeEndpoints{byTenant: map[uuid.UUID][]domain.Endpoint{tenant: nil}}
	svc := ingest.NewService(msgs, eps, dels)

	key := "race-key"
	// Simulate a concurrent winner: right when our Create runs, another request
	// commits the same (tenant, key) first, so our insert hits the unique
	// constraint (ErrDuplicate) and Accept must re-fetch the winner.
	winnerID := uuid.New()
	msgs.onCreate = func() {
		msgs.insert(domain.Message{ID: winnerID, TenantID: tenant, EventType: "order.paid", IdempotencyKey: &key})
		msgs.onCreate = nil // fire only once
	}

	res, err := svc.Accept(context.Background(), tenant, "order.paid", json.RawMessage(`{}`), &key)
	if err != nil {
		t.Fatalf("Accept under race: %v", err)
	}
	if !res.Replayed {
		t.Fatal("a lost create race must resolve to a replay, not an error")
	}
	if res.Message.ID != winnerID {
		t.Fatalf("race replay returned %s, want the winner %s", res.Message.ID, winnerID)
	}
	if msgs.count() != 1 {
		t.Fatalf("exactly one message must survive the race, have %d", msgs.count())
	}
}

// --- in-memory fakes --------------------------------------------------------

func mapKey(tenant uuid.UUID, key string) string { return tenant.String() + "|" + key }

type fakeMessages struct {
	mu       sync.Mutex
	byID     map[uuid.UUID]domain.Message
	byKey    map[string]uuid.UUID
	onCreate func()
}

func newFakeMessages() *fakeMessages {
	return &fakeMessages{byID: map[uuid.UUID]domain.Message{}, byKey: map[string]uuid.UUID{}}
}

// insert stores m directly, bypassing the onCreate hook (used to seed a race).
func (f *fakeMessages) insert(m domain.Message) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.byID[m.ID] = m
	if m.IdempotencyKey != nil {
		f.byKey[mapKey(m.TenantID, *m.IdempotencyKey)] = m.ID
	}
}

func (f *fakeMessages) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.byID)
}

func (f *fakeMessages) Create(_ context.Context, m domain.Message) (domain.Message, error) {
	if f.onCreate != nil {
		f.onCreate()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if m.IdempotencyKey != nil {
		if _, dup := f.byKey[mapKey(m.TenantID, *m.IdempotencyKey)]; dup {
			return domain.Message{}, domain.ErrDuplicate
		}
	}
	m.ID = uuid.New()
	f.byID[m.ID] = m
	if m.IdempotencyKey != nil {
		f.byKey[mapKey(m.TenantID, *m.IdempotencyKey)] = m.ID
	}
	return m, nil
}

func (f *fakeMessages) GetByID(_ context.Context, id uuid.UUID) (domain.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.byID[id]
	if !ok {
		return domain.Message{}, domain.ErrNotFound
	}
	return m, nil
}

func (f *fakeMessages) GetByIdempotencyKey(_ context.Context, tenant uuid.UUID, key string) (domain.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id, ok := f.byKey[mapKey(tenant, key)]
	if !ok {
		return domain.Message{}, domain.ErrNotFound
	}
	return f.byID[id], nil
}

type fakeEndpoints struct {
	byTenant map[uuid.UUID][]domain.Endpoint
}

func (f *fakeEndpoints) ListByTenant(_ context.Context, tenant uuid.UUID) ([]domain.Endpoint, error) {
	return f.byTenant[tenant], nil
}

func (f *fakeEndpoints) Create(context.Context, domain.Endpoint) (domain.Endpoint, error) {
	return domain.Endpoint{}, domain.ErrNotFound
}
func (f *fakeEndpoints) GetByID(context.Context, uuid.UUID) (domain.Endpoint, error) {
	return domain.Endpoint{}, domain.ErrNotFound
}
func (f *fakeEndpoints) Update(context.Context, domain.Endpoint) (domain.Endpoint, error) {
	return domain.Endpoint{}, domain.ErrNotFound
}
func (f *fakeEndpoints) Delete(context.Context, uuid.UUID) error { return domain.ErrNotFound }

type fakeDeliveries struct {
	mu   sync.Mutex
	byID map[uuid.UUID]domain.Delivery
}

func newFakeDeliveries() *fakeDeliveries {
	return &fakeDeliveries{byID: map[uuid.UUID]domain.Delivery{}}
}

func (f *fakeDeliveries) Create(_ context.Context, d domain.Delivery) (domain.Delivery, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d.ID = uuid.New()
	d.Status = domain.DeliveryPending
	f.byID[d.ID] = d
	return d, nil
}

func (f *fakeDeliveries) GetByID(_ context.Context, id uuid.UUID) (domain.Delivery, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.byID[id]
	if !ok {
		return domain.Delivery{}, domain.ErrNotFound
	}
	return d, nil
}

func (f *fakeDeliveries) ListByMessage(_ context.Context, messageID uuid.UUID) ([]domain.Delivery, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := []domain.Delivery{}
	for _, d := range f.byID {
		if d.MessageID == messageID {
			out = append(out, d)
		}
	}
	return out, nil
}

func (f *fakeDeliveries) ListDue(context.Context, int) ([]domain.Delivery, error) { return nil, nil }
func (f *fakeDeliveries) RecordAttempt(context.Context, domain.DeliveryAttempt) (domain.DeliveryAttempt, error) {
	return domain.DeliveryAttempt{}, nil
}
func (f *fakeDeliveries) ListAttempts(context.Context, uuid.UUID) ([]domain.DeliveryAttempt, error) {
	return nil, nil
}
