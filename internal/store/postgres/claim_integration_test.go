package postgres_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/c0dem4sters/relay/internal/domain"
	"github.com/c0dem4sters/relay/internal/store/postgres"
)

// seedDeliveries creates a tenant, one active endpoint, one message, and n
// pending deliveries (all immediately due), returning their ids and the repo.
func seedDeliveries(t *testing.T, pool *pgxpool.Pool, n int) (*postgres.DeliveryRepo, []uuid.UUID) {
	t.Helper()
	ctx := context.Background()

	tenant, err := postgres.NewTenantRepo(pool).Create(ctx, domain.Tenant{Name: "claim-test"})
	if err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	ep, err := postgres.NewEndpointRepo(pool).Create(ctx, domain.Endpoint{
		TenantID:   tenant.ID,
		URL:        "https://claim.test/hook",
		Secret:     "s",
		EventTypes: []string{"t"},
		IsActive:   true,
	})
	if err != nil {
		t.Fatalf("create endpoint: %v", err)
	}
	msg, err := postgres.NewMessageRepo(pool).Create(ctx, domain.Message{
		TenantID:  tenant.ID,
		EventType: "t",
		Payload:   json.RawMessage(`{}`),
	})
	if err != nil {
		t.Fatalf("create message: %v", err)
	}

	repo := postgres.NewDeliveryRepo(pool)
	ids := make([]uuid.UUID, 0, n)
	for i := 0; i < n; i++ {
		d, err := repo.Create(ctx, domain.Delivery{MessageID: msg.ID, EndpointID: ep.ID})
		if err != nil {
			t.Fatalf("create delivery %d: %v", i, err)
		}
		ids = append(ids, d.ID)
	}
	return repo, ids
}

// TestClaimDueNoDoubleDispatch is the adversarial atomicity check: several
// workers claiming concurrently must partition the due deliveries -- never hand
// the same id to two of them, and together claim them all exactly once.
func TestClaimDueNoDoubleDispatch(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()

	const total, workers = 60, 6
	repo, ids := seedDeliveries(t, pool, total)
	want := make(map[uuid.UUID]bool, total)
	for _, id := range ids {
		want[id] = true
	}

	var wg sync.WaitGroup
	results := make([][]domain.Delivery, workers)
	errs := make([]error, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			// Each worker asks for the whole set; SKIP LOCKED must still keep them
			// disjoint.
			results[w], errs[w] = repo.ClaimDue(ctx, total, 5*time.Second)
		}(w)
	}
	wg.Wait()

	seen := make(map[uuid.UUID]int)
	claimed := 0
	for w := 0; w < workers; w++ {
		if errs[w] != nil {
			t.Fatalf("worker %d claim: %v", w, errs[w])
		}
		for _, d := range results[w] {
			seen[d.ID]++
			claimed++
			if d.Status != domain.DeliveryInFlight {
				t.Errorf("claimed delivery %s status = %s, want in_flight", d.ID, d.Status)
			}
			if !want[d.ID] {
				t.Errorf("worker %d claimed unknown delivery %s", w, d.ID)
			}
		}
	}
	for id, c := range seen {
		if c != 1 {
			t.Errorf("delivery %s was claimed %d times (double dispatch!)", id, c)
		}
	}
	if claimed != total {
		t.Fatalf("claimed %d deliveries across all workers, want exactly %d", claimed, total)
	}
	if len(seen) != total {
		t.Fatalf("claimed %d distinct deliveries, want %d", len(seen), total)
	}
}

// TestClaimDueLeaseSemantics proves a claim marks rows in_flight and pushes
// next_attempt_at into the future (the lease), and updates updated_at.
func TestClaimDueLeaseSemantics(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()

	repo, ids := seedDeliveries(t, pool, 1)
	before, err := repo.GetByID(ctx, ids[0])
	if err != nil {
		t.Fatalf("get before: %v", err)
	}

	claimed, err := repo.ClaimDue(ctx, 10, 30*time.Second)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if len(claimed) != 1 || claimed[0].ID != ids[0] {
		t.Fatalf("claim returned %+v, want the one due delivery", claimed)
	}
	// The claim owns attempt_count (increments it) and mints a fencing token; the
	// returned row must already carry both.
	if claimed[0].AttemptCount != before.AttemptCount+1 {
		t.Errorf("claimed attempt_count = %d, want %d (incremented by the claim)", claimed[0].AttemptCount, before.AttemptCount+1)
	}
	if claimed[0].ClaimToken == uuid.Nil {
		t.Error("claim did not set a claim token on the returned row")
	}

	after, err := repo.GetByID(ctx, ids[0])
	if err != nil {
		t.Fatalf("get after: %v", err)
	}
	if after.Status != domain.DeliveryInFlight {
		t.Errorf("status = %s, want in_flight", after.Status)
	}
	if !after.NextAttemptAt.After(before.NextAttemptAt) {
		t.Errorf("next_attempt_at not extended: before %s after %s", before.NextAttemptAt, after.NextAttemptAt)
	}
	if !after.UpdatedAt.After(before.UpdatedAt) {
		t.Errorf("updated_at not bumped: before %s after %s", before.UpdatedAt, after.UpdatedAt)
	}
}

// TestClaimDueReclaimsExpiredLeasesOnly proves crash recovery: an in_flight row
// whose lease has expired is reclaimed, while one whose lease is still active (a
// worker mid-delivery) and a terminal row are left alone.
func TestClaimDueReclaimsExpiredLeasesOnly(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()

	repo, ids := seedDeliveries(t, pool, 3)
	expired, active, succeeded := ids[0], ids[1], ids[2]

	// A crashed worker: in_flight with a lease that already expired.
	mustExec(t, pool, `UPDATE deliveries SET status='in_flight', next_attempt_at = now() - interval '1 second' WHERE id = $1`, expired)
	// A healthy worker mid-delivery: in_flight with a lease still in the future.
	mustExec(t, pool, `UPDATE deliveries SET status='in_flight', next_attempt_at = now() + interval '1 hour' WHERE id = $1`, active)
	// A finished delivery: terminal, must never be reclaimed even though due.
	mustExec(t, pool, `UPDATE deliveries SET status='success', next_attempt_at = now() - interval '1 hour' WHERE id = $1`, succeeded)

	claimed, err := repo.ClaimDue(ctx, 10, 30*time.Second)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	got := make(map[uuid.UUID]bool)
	for _, d := range claimed {
		got[d.ID] = true
	}
	if !got[expired] {
		t.Error("expired-lease in_flight delivery was not reclaimed (crash recovery failed)")
	}
	if got[active] {
		t.Error("active-lease in_flight delivery was reclaimed (would double-dispatch a live worker's row)")
	}
	if got[succeeded] {
		t.Error("terminal success delivery was reclaimed")
	}
}

func mustExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("exec %q: %v", sql, err)
	}
}
