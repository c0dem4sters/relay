package delivery_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/c0dem4sters/relay/internal/delivery"
	"github.com/c0dem4sters/relay/internal/domain"
)

// fakeProcStore is an in-memory domain.DeliveryProcessorStore that counts calls
// and returns a fixed `applied` for every fenced write, so we can drive the
// Processor's lost-lease (applied=false) drop path without a database.
type fakeProcStore struct {
	dispatch domain.DeliveryDispatch
	applied  bool // what the fenced writes return

	recordCalls     int
	succeededCalls  int
	rescheduleCalls int
	exhaustedCalls  int
}

func (f *fakeProcStore) GetDispatch(context.Context, uuid.UUID) (domain.DeliveryDispatch, error) {
	return f.dispatch, nil
}

func (f *fakeProcStore) RecordAttempt(_ context.Context, a domain.DeliveryAttempt) (domain.DeliveryAttempt, error) {
	f.recordCalls++
	a.ID = uuid.New()
	return a, nil
}

func (f *fakeProcStore) MarkSucceeded(context.Context, uuid.UUID, uuid.UUID, int) (bool, error) {
	f.succeededCalls++
	return f.applied, nil
}

func (f *fakeProcStore) Reschedule(context.Context, uuid.UUID, uuid.UUID, time.Duration, *int, *string) (bool, error) {
	f.rescheduleCalls++
	return f.applied, nil
}

func (f *fakeProcStore) MarkExhausted(context.Context, uuid.UUID, uuid.UUID, *int, *string) (bool, error) {
	f.exhaustedCalls++
	return f.applied, nil
}

// claimedDelivery builds a delivery as if freshly claimed: a future lease and a
// token, with the given (already-incremented) attempt count.
func claimedDelivery(attemptCount int) domain.Delivery {
	return domain.Delivery{
		ID:            uuid.New(),
		AttemptCount:  attemptCount,
		NextAttemptAt: time.Now().Add(5 * time.Second), // deadline stays in the future
		ClaimToken:    uuid.New(),
	}
}

// TestProcessDropsStaleWrites drives each transition site with a fenced write that
// reports applied=false (this worker lost its lease). Process must drop the write,
// return nil (not an error), and issue no other terminal write.
func TestProcessDropsStaleWrites(t *testing.T) {
	activeDispatch := domain.DeliveryDispatch{
		EndpointActive: true,
		EventType:      "t",
		Payload:        json.RawMessage(`{}`),
	}

	cases := []struct {
		name        string
		dispatch    domain.DeliveryDispatch
		stubCode    int
		maxAttempts int
		attempt     int
		wantHit     bool // whether the HTTP stub should have been hit
		check       func(t *testing.T, f *fakeProcStore)
	}{
		{
			name:        "success site",
			dispatch:    activeDispatch,
			stubCode:    200,
			maxAttempts: 5,
			attempt:     1,
			wantHit:     true,
			check: func(t *testing.T, f *fakeProcStore) {
				if f.succeededCalls != 1 {
					t.Errorf("MarkSucceeded calls = %d, want 1", f.succeededCalls)
				}
				if f.rescheduleCalls != 0 || f.exhaustedCalls != 0 {
					t.Errorf("other writes issued after a dropped success: reschedule=%d exhausted=%d", f.rescheduleCalls, f.exhaustedCalls)
				}
			},
		},
		{
			name:        "reschedule site",
			dispatch:    activeDispatch,
			stubCode:    500,
			maxAttempts: 5,
			attempt:     1, // 1 < 5 -> reschedule
			wantHit:     true,
			check: func(t *testing.T, f *fakeProcStore) {
				if f.rescheduleCalls != 1 {
					t.Errorf("Reschedule calls = %d, want 1", f.rescheduleCalls)
				}
				if f.succeededCalls != 0 || f.exhaustedCalls != 0 {
					t.Errorf("other writes issued after a dropped reschedule: succeeded=%d exhausted=%d", f.succeededCalls, f.exhaustedCalls)
				}
			},
		},
		{
			name:        "exhaust site",
			dispatch:    activeDispatch,
			stubCode:    500,
			maxAttempts: 1,
			attempt:     1, // 1 >= 1 -> exhaust
			wantHit:     true,
			check: func(t *testing.T, f *fakeProcStore) {
				if f.exhaustedCalls != 1 {
					t.Errorf("MarkExhausted calls = %d, want 1", f.exhaustedCalls)
				}
				if f.succeededCalls != 0 || f.rescheduleCalls != 0 {
					t.Errorf("other writes issued after a dropped exhaust: succeeded=%d reschedule=%d", f.succeededCalls, f.rescheduleCalls)
				}
			},
		},
		{
			name:        "skip-inactive site",
			dispatch:    domain.DeliveryDispatch{EndpointActive: false, EventType: "t", Payload: json.RawMessage(`{}`)},
			maxAttempts: 5,
			attempt:     1,
			wantHit:     false,
			check: func(t *testing.T, f *fakeProcStore) {
				if f.exhaustedCalls != 1 {
					t.Errorf("MarkExhausted calls = %d, want 1", f.exhaustedCalls)
				}
				if f.recordCalls != 0 {
					t.Errorf("recorded an attempt for a skipped (inactive) endpoint: %d", f.recordCalls)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var s *stub
			disp := tc.dispatch
			if tc.wantHit {
				s = newStub(t, tc.stubCode)
				disp.EndpointURL = s.srv.URL
			}
			store := &fakeProcStore{dispatch: disp, applied: false} // every write reports lease lost
			proc := delivery.NewProcessor(store, delivery.NewSender(2*time.Second, delivery.AllowAll), tinyBackoff, tc.maxAttempts, tinyMargin, discardLogger())

			err := proc.Process(context.Background(), claimedDelivery(tc.attempt))
			if err != nil {
				t.Fatalf("Process returned error on a dropped (applied=false) write: %v", err)
			}
			tc.check(t, store)
			if s != nil && !tc.wantHit && s.count() != 0 {
				t.Errorf("stub hit %d times for a skipped endpoint", s.count())
			}
		})
	}
}

// TestProcessAppliedSuccess is the positive control: when the fenced write applies
// (applied=true), Process still returns nil and issues exactly the one write.
func TestProcessAppliedSuccess(t *testing.T) {
	s := newStub(t, 200)
	store := &fakeProcStore{
		dispatch: domain.DeliveryDispatch{EndpointActive: true, EndpointURL: s.srv.URL, EventType: "t", Payload: json.RawMessage(`{}`)},
		applied:  true,
	}
	proc := delivery.NewProcessor(store, delivery.NewSender(2*time.Second, delivery.AllowAll), tinyBackoff, 5, tinyMargin, discardLogger())

	if err := proc.Process(context.Background(), claimedDelivery(1)); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if store.succeededCalls != 1 || store.recordCalls != 1 {
		t.Errorf("succeeded=%d record=%d, want 1/1", store.succeededCalls, store.recordCalls)
	}
	if store.rescheduleCalls != 0 || store.exhaustedCalls != 0 {
		t.Errorf("unexpected extra writes: reschedule=%d exhausted=%d", store.rescheduleCalls, store.exhaustedCalls)
	}
}
