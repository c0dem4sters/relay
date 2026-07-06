package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/c0dem4sters/relay/internal/domain"
	"github.com/c0dem4sters/relay/internal/store/postgres"
)

// seedOne creates a fresh tenant, endpoint (in the requested state), message, and
// a single pending delivery, returning the delivery repo and the created delivery.
func seedOne(t *testing.T, pool *pgxpool.Pool, active, deleted bool) (*postgres.DeliveryRepo, domain.Delivery) {
	t.Helper()
	ctx := context.Background()

	tenant, err := postgres.NewTenantRepo(pool).Create(ctx, domain.Tenant{Name: "wr"})
	if err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	epRepo := postgres.NewEndpointRepo(pool)
	ep, err := epRepo.Create(ctx, domain.Endpoint{
		TenantID:   tenant.ID,
		URL:        "https://writes.test/hook",
		Secret:     "sekret",
		EventTypes: []string{"t"},
		IsActive:   active,
	})
	if err != nil {
		t.Fatalf("create endpoint: %v", err)
	}
	if deleted {
		if err := epRepo.Delete(ctx, ep.ID); err != nil {
			t.Fatalf("soft-delete endpoint: %v", err)
		}
	}
	msg, err := postgres.NewMessageRepo(pool).Create(ctx, domain.Message{
		TenantID:  tenant.ID,
		EventType: "t",
		Payload:   json.RawMessage(`{"k":1}`),
	})
	if err != nil {
		t.Fatalf("create message: %v", err)
	}
	repo := postgres.NewDeliveryRepo(pool)
	del, err := repo.Create(ctx, domain.Delivery{MessageID: msg.ID, EndpointID: ep.ID})
	if err != nil {
		t.Fatalf("create delivery: %v", err)
	}
	return repo, del
}

// claimSingle claims and returns the one due delivery on a fresh pool.
func claimSingle(t *testing.T, repo *postgres.DeliveryRepo) domain.Delivery {
	t.Helper()
	claimed, err := repo.ClaimDue(context.Background(), 10, 30*time.Second)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if len(claimed) != 1 {
		t.Fatalf("claimed %d, want exactly 1", len(claimed))
	}
	if claimed[0].ClaimToken == uuid.Nil {
		t.Fatal("claim did not set a token")
	}
	if claimed[0].AttemptCount != 1 {
		t.Fatalf("claim attempt_count = %d, want 1 (claim increments)", claimed[0].AttemptCount)
	}
	return claimed[0]
}

func TestGetDispatch(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()

	cases := []struct {
		name        string
		active      bool
		deleted     bool
		wantActive  bool
		wantDeleted bool
	}{
		{"active", true, false, true, false},
		{"inactive", false, false, false, false},
		{"soft-deleted", true, true, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, del := seedOne(t, pool, tc.active, tc.deleted)
			disp, err := repo.GetDispatch(ctx, del.ID)
			if err != nil {
				t.Fatalf("GetDispatch: %v", err)
			}
			if disp.EndpointActive != tc.wantActive || disp.EndpointDeleted != tc.wantDeleted {
				t.Errorf("active/deleted = %v/%v, want %v/%v", disp.EndpointActive, disp.EndpointDeleted, tc.wantActive, tc.wantDeleted)
			}
			if disp.EndpointURL != "https://writes.test/hook" || disp.EndpointSecret != "sekret" {
				t.Errorf("url/secret mismapped: %+v", disp)
			}
			if disp.EventType != "t" || len(disp.Payload) == 0 {
				t.Errorf("event/payload mismapped: %+v", disp)
			}
		})
	}

	if _, err := postgres.NewDeliveryRepo(pool).GetDispatch(ctx, uuid.New()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("GetDispatch(missing) = %v, want ErrNotFound", err)
	}
}

func TestMarkSucceeded(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	repo, del := seedOne(t, pool, true, false)
	claimed := claimSingle(t, repo)

	applied, err := repo.MarkSucceeded(ctx, del.ID, claimed.ClaimToken, 201)
	if err != nil {
		t.Fatalf("MarkSucceeded: %v", err)
	}
	if !applied {
		t.Fatal("MarkSucceeded applied=false with the correct token")
	}
	got, _ := repo.GetByID(ctx, del.ID)
	if got.Status != domain.DeliverySuccess {
		t.Errorf("status = %s, want success", got.Status)
	}
	if got.LastStatusCode == nil || *got.LastStatusCode != 201 {
		t.Errorf("last_status_code = %v, want 201", got.LastStatusCode)
	}
	if got.LastError != nil {
		t.Errorf("last_error = %v, want nil (cleared on success)", got.LastError)
	}
	if got.AttemptCount != 1 {
		t.Errorf("attempt_count = %d, want 1 (owned by claim, untouched by success)", got.AttemptCount)
	}
}

func TestReschedule(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	repo, del := seedOne(t, pool, true, false)
	claimed := claimSingle(t, repo)

	code := 503
	reason := "received HTTP 503"
	// Reschedule sets next_attempt_at = DB now() + backoff, so it lands in the
	// future relative to the moment we call it (the claim's longer lease is
	// replaced by the actual, sooner retry time).
	t0 := time.Now()
	applied, err := repo.Reschedule(ctx, del.ID, claimed.ClaimToken, 2*time.Second, &code, &reason)
	if err != nil {
		t.Fatalf("Reschedule: %v", err)
	}
	if !applied {
		t.Fatal("Reschedule applied=false with the correct token")
	}
	got, _ := repo.GetByID(ctx, del.ID)
	if got.Status != domain.DeliveryPending {
		t.Errorf("status = %s, want pending", got.Status)
	}
	if !got.NextAttemptAt.After(t0) {
		t.Errorf("next_attempt_at not in the future: %s (reschedule called at %s)", got.NextAttemptAt, t0)
	}
	if got.LastStatusCode == nil || *got.LastStatusCode != 503 {
		t.Errorf("last_status_code = %v, want 503", got.LastStatusCode)
	}
	if got.LastError == nil || *got.LastError != "received HTTP 503" {
		t.Errorf("last_error = %v, want the reason", got.LastError)
	}
	if got.AttemptCount != 1 {
		t.Errorf("attempt_count = %d, want 1 (owned by claim, untouched by reschedule)", got.AttemptCount)
	}
}

func TestMarkExhausted(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()

	t.Run("retry exhausted", func(t *testing.T) {
		repo, del := seedOne(t, pool, true, false)
		claimed := claimSingle(t, repo)
		code := 500
		reason := "received HTTP 500"
		applied, err := repo.MarkExhausted(ctx, del.ID, claimed.ClaimToken, &code, &reason)
		if err != nil {
			t.Fatalf("MarkExhausted: %v", err)
		}
		if !applied {
			t.Fatal("MarkExhausted applied=false with the correct token")
		}
		got, _ := repo.GetByID(ctx, del.ID)
		if got.Status != domain.DeliveryExhausted {
			t.Errorf("status = %s, want exhausted", got.Status)
		}
		if got.LastError == nil || *got.LastError != "received HTTP 500" {
			t.Errorf("last_error = %v, want the reason", got.LastError)
		}
	})

	t.Run("skipped no status", func(t *testing.T) {
		repo, del := seedOne(t, pool, true, false)
		claimed := claimSingle(t, repo)
		reason := "endpoint inactive or soft-deleted; delivery not attempted"
		applied, err := repo.MarkExhausted(ctx, del.ID, claimed.ClaimToken, nil, &reason)
		if err != nil {
			t.Fatalf("MarkExhausted: %v", err)
		}
		if !applied {
			t.Fatal("MarkExhausted applied=false with the correct token")
		}
		got, _ := repo.GetByID(ctx, del.ID)
		if got.Status != domain.DeliveryExhausted {
			t.Errorf("status = %s, want exhausted", got.Status)
		}
		if got.LastStatusCode != nil {
			t.Errorf("last_status_code = %v, want nil (no HTTP attempt)", got.LastStatusCode)
		}
	})
}

// TestFenceRejectsStaleToken proves the fence: a write with the wrong claim token
// affects 0 rows (applied=false) and leaves the row untouched, while the correct
// token applies.
func TestFenceRejectsStaleToken(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	repo, del := seedOne(t, pool, true, false)
	claimed := claimSingle(t, repo)

	wrong := uuid.New()
	applied, err := repo.MarkSucceeded(ctx, del.ID, wrong, 200)
	if err != nil {
		t.Fatalf("MarkSucceeded(wrong token): %v", err)
	}
	if applied {
		t.Fatal("MarkSucceeded applied with a WRONG token; the fence did not hold")
	}
	got, _ := repo.GetByID(ctx, del.ID)
	if got.Status != domain.DeliveryInFlight {
		t.Fatalf("row mutated by a wrong-token write: status = %s, want in_flight", got.Status)
	}

	applied, err = repo.MarkSucceeded(ctx, del.ID, claimed.ClaimToken, 200)
	if err != nil {
		t.Fatalf("MarkSucceeded(correct token): %v", err)
	}
	if !applied {
		t.Fatal("MarkSucceeded with the correct token did not apply")
	}
}

// TestFenceBlocksClobberOfTerminal reproduces the durability bug the hunters
// found: worker A claims (T1) and stalls; its lease expires; worker B reclaims
// (T2) and marks the delivery success; then stale worker A tries to reschedule
// with T1. Without the fence, A's write matches on id alone and RESURRECTS the
// terminal row back to 'pending' (an infinite-redelivery clobber). The fence must
// drop A's write and leave the row 'success'.
func TestFenceBlocksClobberOfTerminal(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	repo, del := seedOne(t, pool, true, false)

	// Worker A claims -> token T1.
	a := claimSingle(t, repo)
	t1 := a.ClaimToken

	// A stalls; its lease expires (force next_attempt_at into the past).
	mustExec(t, pool, `UPDATE deliveries SET next_attempt_at = now() - interval '1 second' WHERE id = $1`, del.ID)

	// Worker B reclaims -> fresh token T2 (distinct), attempt_count now 2.
	b, err := repo.ClaimDue(ctx, 10, 30*time.Second)
	if err != nil {
		t.Fatalf("reclaim: %v", err)
	}
	if len(b) != 1 || b[0].ID != del.ID {
		t.Fatalf("reclaim returned %+v, want the stalled delivery", b)
	}
	t2 := b[0].ClaimToken
	if t2 == t1 {
		t.Fatal("reclaim did not mint a fresh token")
	}

	// Worker B completes the delivery successfully.
	appliedB, err := repo.MarkSucceeded(ctx, del.ID, t2, 200)
	if err != nil || !appliedB {
		t.Fatalf("worker B MarkSucceeded: applied=%v err=%v", appliedB, err)
	}

	// Stale worker A wakes up and tries to reschedule with T1 -- the clobber.
	appliedA, err := repo.Reschedule(ctx, del.ID, t1, 100*time.Millisecond, nil, nil)
	if err != nil {
		t.Fatalf("stale reschedule: %v", err)
	}
	if appliedA {
		t.Fatal("FENCE BREACH: a stale-token write resurrected a terminal delivery")
	}
	got, _ := repo.GetByID(ctx, del.ID)
	if got.Status != domain.DeliverySuccess {
		t.Fatalf("terminal delivery was clobbered to %s; want it to stay success", got.Status)
	}
}
