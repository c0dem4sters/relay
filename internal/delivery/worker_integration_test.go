package delivery_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib" // database/sql driver "pgx", used by goose
	"github.com/pressly/goose/v3"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/c0dem4sters/relay/internal/delivery"
	"github.com/c0dem4sters/relay/internal/dispatch"
	"github.com/c0dem4sters/relay/internal/domain"
	"github.com/c0dem4sters/relay/internal/store/postgres"
)

// --- test harness ----------------------------------------------------------

func newDeliveryPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	testcontainers.SkipIfProviderIsNotHealthy(t)

	ctx := context.Background()
	ctr, err := tcpostgres.Run(ctx, "postgres:16-alpine",
		tcpostgres.WithDatabase("relay"),
		tcpostgres.WithUsername("relay"),
		tcpostgres.WithPassword("relay"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).WithStartupTimeout(90*time.Second),
		),
	)
	if err != nil {
		t.Fatalf("start postgres container: %v", err)
	}
	t.Cleanup(func() { _ = ctr.Terminate(context.Background()) })

	dsn, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("connection string: %v", err)
	}

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatalf("goose dialect: %v", err)
	}
	_, thisFile, _, _ := runtime.Caller(0)
	migrations := filepath.Join(filepath.Dir(thisFile), "..", "..", "db", "migrations")
	if err := goose.Up(db, migrations); err != nil {
		t.Fatalf("goose up: %v", err)
	}
	_ = db.Close()

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// seedOpts controls the endpoint state a delivery is fanned out to.
type seedOpts struct {
	url     string
	active  bool
	deleted bool
}

// seedDelivery creates a tenant, an endpoint in the requested state, a message,
// and a single pending delivery to that endpoint, returning the delivery repo
// and the created delivery.
func seedDelivery(t *testing.T, pool *pgxpool.Pool, opts seedOpts) (*postgres.DeliveryRepo, domain.Delivery) {
	t.Helper()
	ctx := context.Background()

	tenant, err := postgres.NewTenantRepo(pool).Create(ctx, domain.Tenant{Name: "wk"})
	if err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	epRepo := postgres.NewEndpointRepo(pool)
	ep, err := epRepo.Create(ctx, domain.Endpoint{
		TenantID:   tenant.ID,
		URL:        opts.url,
		Secret:     "s",
		EventTypes: []string{"t"},
		IsActive:   opts.active,
	})
	if err != nil {
		t.Fatalf("create endpoint: %v", err)
	}
	if opts.deleted {
		if err := epRepo.Delete(ctx, ep.ID); err != nil {
			t.Fatalf("soft-delete endpoint: %v", err)
		}
	}
	msg, err := postgres.NewMessageRepo(pool).Create(ctx, domain.Message{
		TenantID:  tenant.ID,
		EventType: "t",
		Payload:   json.RawMessage(`{"hello":"world"}`),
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

// stub is a programmable HTTP receiver that records how many times it was hit and
// returns a sequence of status codes (the last repeats for subsequent hits).
type stub struct {
	srv  *httptest.Server
	mu   sync.Mutex
	hits int
	code []int
}

func newStub(t *testing.T, codes ...int) *stub {
	t.Helper()
	s := &stub{code: codes}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		i := s.hits
		s.hits++
		s.mu.Unlock()
		if i >= len(s.code) {
			i = len(s.code) - 1
		}
		w.WriteHeader(s.code[i])
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *stub) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits
}

// tinyBackoff is a fast full-jitter backoff for tests.
var tinyBackoff = delivery.Backoff{Base: 40 * time.Millisecond, Factor: 2, Cap: 200 * time.Millisecond}

// tinyMargin keeps the per-attempt deadline comfortably inside the test lease
// (claims use a 5s lease, so a deadline of next_attempt_at-200ms is ~4.8s out).
const tinyMargin = 200 * time.Millisecond

// claimOne claims and returns exactly one delivery, waiting out any backoff.
func claimOne(t *testing.T, c *dispatch.Claimer, id uuid.UUID) domain.Delivery {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		batch, err := c.Claim(context.Background())
		if err != nil {
			t.Fatalf("claim: %v", err)
		}
		for _, d := range batch {
			if d.ID == id {
				return d
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("delivery %s never became claimable", id)
	return domain.Delivery{}
}

// --- tests -----------------------------------------------------------------

func TestDeliverHappyPath(t *testing.T) {
	pool := newDeliveryPool(t)
	ctx := context.Background()
	s := newStub(t, http.StatusOK)
	repo, del := seedDelivery(t, pool, seedOpts{url: s.srv.URL, active: true})

	claimer := dispatch.NewClaimer(repo, 10, 5*time.Second)
	// AllowAll: the stub is on 127.0.0.1, which the production guard blocks.
	proc := delivery.NewProcessor(repo, delivery.NewSender(2*time.Second, delivery.AllowAll), tinyBackoff, 5, tinyMargin, discardLogger())

	claimed := claimOne(t, claimer, del.ID)
	if err := proc.Process(ctx, claimed); err != nil {
		t.Fatalf("process: %v", err)
	}

	got, _ := repo.GetByID(ctx, del.ID)
	if got.Status != domain.DeliverySuccess {
		t.Fatalf("status = %s, want success", got.Status)
	}
	if got.AttemptCount != 1 {
		t.Errorf("attempt_count = %d, want 1", got.AttemptCount)
	}
	if got.LastStatusCode == nil || *got.LastStatusCode != 200 {
		t.Errorf("last_status_code = %v, want 200", got.LastStatusCode)
	}
	attempts, _ := repo.ListAttempts(ctx, del.ID)
	if len(attempts) != 1 {
		t.Fatalf("recorded %d attempts, want 1", len(attempts))
	}
	if s.count() != 1 {
		t.Errorf("stub hit %d times, want 1", s.count())
	}
}

func TestDeliverRetryThenSuccess(t *testing.T) {
	pool := newDeliveryPool(t)
	ctx := context.Background()
	s := newStub(t, http.StatusInternalServerError, http.StatusOK) // 500 then 200
	repo, del := seedDelivery(t, pool, seedOpts{url: s.srv.URL, active: true})

	claimer := dispatch.NewClaimer(repo, 10, 5*time.Second)
	proc := delivery.NewProcessor(repo, delivery.NewSender(2*time.Second, delivery.AllowAll), tinyBackoff, 5, tinyMargin, discardLogger())

	// Attempt 1: 500 -> reschedule to pending with a future next_attempt_at.
	// The claim OWNS attempt_count, so the first claim already incremented it to 1
	// and handed us a fencing token.
	a1 := claimOne(t, claimer, del.ID)
	if a1.AttemptCount != 1 {
		t.Fatalf("first claim attempt_count = %d, want 1 (claim increments)", a1.AttemptCount)
	}
	if a1.ClaimToken == uuid.Nil {
		t.Fatal("first claim did not set a claim token")
	}
	if err := proc.Process(ctx, a1); err != nil {
		t.Fatalf("process attempt 1: %v", err)
	}
	mid, _ := repo.GetByID(ctx, del.ID)
	if mid.Status != domain.DeliveryPending {
		t.Fatalf("after transient failure status = %s, want pending", mid.Status)
	}
	if mid.AttemptCount != 1 {
		t.Errorf("attempt_count = %d, want 1 (reschedule must not touch it)", mid.AttemptCount)
	}
	if mid.LastError == nil || *mid.LastError != "received HTTP 500" {
		t.Errorf("last_error = %v, want \"received HTTP 500\"", mid.LastError)
	}
	// next_attempt_at must have been pushed forward from its original due time.
	if !mid.NextAttemptAt.After(del.NextAttemptAt) {
		t.Errorf("next_attempt_at not pushed into the future: was %s now %s", del.NextAttemptAt, mid.NextAttemptAt)
	}
	if mid.LastStatusCode == nil || *mid.LastStatusCode != 500 {
		t.Errorf("last_status_code = %v, want 500", mid.LastStatusCode)
	}

	// Attempt 2: 200 -> success. The reclaim minted a fresh token distinct from a1.
	a2 := claimOne(t, claimer, del.ID)
	if a2.AttemptCount != 2 {
		t.Fatalf("second claim attempt_count = %d, want 2 (claim increments again)", a2.AttemptCount)
	}
	if a2.ClaimToken == a1.ClaimToken {
		t.Error("reclaim did not mint a fresh claim token")
	}
	if err := proc.Process(ctx, a2); err != nil {
		t.Fatalf("process attempt 2: %v", err)
	}

	got, _ := repo.GetByID(ctx, del.ID)
	if got.Status != domain.DeliverySuccess {
		t.Fatalf("final status = %s, want success", got.Status)
	}
	if got.AttemptCount != 2 {
		t.Errorf("attempt_count = %d, want 2", got.AttemptCount)
	}
	attempts, _ := repo.ListAttempts(ctx, del.ID)
	if len(attempts) != 2 {
		t.Fatalf("recorded %d attempts, want 2", len(attempts))
	}
	if attempts[0].StatusCode == nil || *attempts[0].StatusCode != 500 {
		t.Errorf("attempt 1 status = %v, want 500", attempts[0].StatusCode)
	}
	if attempts[1].StatusCode == nil || *attempts[1].StatusCode != 200 {
		t.Errorf("attempt 2 status = %v, want 200", attempts[1].StatusCode)
	}
	if s.count() != 2 {
		t.Errorf("stub hit %d times, want 2", s.count())
	}
}

func TestDeliverExhaustion(t *testing.T) {
	pool := newDeliveryPool(t)
	ctx := context.Background()
	s := newStub(t, http.StatusInternalServerError) // always 500
	repo, del := seedDelivery(t, pool, seedOpts{url: s.srv.URL, active: true})

	const maxAttempts = 3
	claimer := dispatch.NewClaimer(repo, 10, 5*time.Second)
	proc := delivery.NewProcessor(repo, delivery.NewSender(2*time.Second, delivery.AllowAll), tinyBackoff, maxAttempts, tinyMargin, discardLogger())

	for i := 0; i < maxAttempts; i++ {
		d := claimOne(t, claimer, del.ID)
		if err := proc.Process(ctx, d); err != nil {
			t.Fatalf("process attempt %d: %v", i+1, err)
		}
	}

	got, _ := repo.GetByID(ctx, del.ID)
	if got.Status != domain.DeliveryExhausted {
		t.Fatalf("status = %s, want exhausted", got.Status)
	}
	if got.AttemptCount != maxAttempts {
		t.Errorf("attempt_count = %d, want %d", got.AttemptCount, maxAttempts)
	}
	attempts, _ := repo.ListAttempts(ctx, del.ID)
	if len(attempts) != maxAttempts {
		t.Fatalf("recorded %d attempts, want %d", len(attempts), maxAttempts)
	}
	if s.count() != maxAttempts {
		t.Errorf("stub hit %d times, want %d", s.count(), maxAttempts)
	}
}

func TestDeliverSkipsInactiveAndDeletedEndpoints(t *testing.T) {
	cases := []struct {
		name string
		opts seedOpts
	}{
		{"inactive", seedOpts{active: false}},
		{"soft-deleted", seedOpts{active: true, deleted: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pool := newDeliveryPool(t)
			ctx := context.Background()
			s := newStub(t, http.StatusOK)
			tc.opts.url = s.srv.URL
			repo, del := seedDelivery(t, pool, tc.opts)

			claimer := dispatch.NewClaimer(repo, 10, 5*time.Second)
			proc := delivery.NewProcessor(repo, delivery.NewSender(2*time.Second, delivery.AllowAll), tinyBackoff, 5, tinyMargin, discardLogger())

			d := claimOne(t, claimer, del.ID)
			if err := proc.Process(ctx, d); err != nil {
				t.Fatalf("process: %v", err)
			}

			got, _ := repo.GetByID(ctx, del.ID)
			if got.Status != domain.DeliveryExhausted {
				t.Fatalf("status = %s, want exhausted (never delivered)", got.Status)
			}
			// The claim counts dispatches, so attempt_count is 1 (this dispatch)
			// even though no HTTP attempt was made and no attempt row was recorded.
			if got.AttemptCount != 1 {
				t.Errorf("attempt_count = %d, want 1 (claim counts the dispatch)", got.AttemptCount)
			}
			if got.LastError == nil {
				t.Error("last_error not set for a skipped endpoint")
			}
			attempts, _ := repo.ListAttempts(ctx, del.ID)
			if len(attempts) != 0 {
				t.Errorf("recorded %d attempts, want 0 (no HTTP attempt made)", len(attempts))
			}
			if s.count() != 0 {
				t.Errorf("stub was hit %d times; an inactive/deleted endpoint must not be delivered to", s.count())
			}
		})
	}
}

// TestDeliverSSRFGuardBlocksLoopback exercises the REAL production guard against
// a stub on 127.0.0.1: the dial must be refused, nothing connects, and the
// delivery ends exhausted with a transport error (no HTTP status).
func TestDeliverSSRFGuardBlocksLoopback(t *testing.T) {
	pool := newDeliveryPool(t)
	ctx := context.Background()
	s := newStub(t, http.StatusOK)
	repo, del := seedDelivery(t, pool, seedOpts{url: s.srv.URL, active: true})

	claimer := dispatch.NewClaimer(repo, 10, 5*time.Second)
	// DEFAULT guard: BlockPrivate rejects 127.0.0.1.
	proc := delivery.NewProcessor(repo, delivery.NewSender(2*time.Second, delivery.BlockPrivate), tinyBackoff, 1, tinyMargin, discardLogger())

	d := claimOne(t, claimer, del.ID)
	if err := proc.Process(ctx, d); err != nil {
		t.Fatalf("process: %v", err)
	}

	got, _ := repo.GetByID(ctx, del.ID)
	if got.Status != domain.DeliveryExhausted {
		t.Fatalf("status = %s, want exhausted (blocked)", got.Status)
	}
	if got.AttemptCount != 1 {
		t.Errorf("attempt_count = %d, want 1", got.AttemptCount)
	}
	if s.count() != 0 {
		t.Fatalf("stub was hit %d times; the SSRF guard failed to block loopback", s.count())
	}
	attempts, _ := repo.ListAttempts(ctx, del.ID)
	if len(attempts) != 1 {
		t.Fatalf("recorded %d attempts, want 1", len(attempts))
	}
	// A blocked dial yields a transport error and no HTTP status.
	if attempts[0].StatusCode != nil {
		t.Errorf("attempt status_code = %v, want nil (never connected)", attempts[0].StatusCode)
	}
	if attempts[0].Error == nil {
		t.Fatal("attempt error not recorded for a blocked dial")
	}
}

// TestRunLoopEndToEnd drives the real worker loop (claim -> pool -> deliver ->
// persist -> graceful drain) against Postgres and a stub, proving the wiring
// works, not just the pieces.
func TestRunLoopEndToEnd(t *testing.T) {
	pool := newDeliveryPool(t)
	ctx := context.Background()
	s := newStub(t, http.StatusOK)
	repo, del := seedDelivery(t, pool, seedOpts{url: s.srv.URL, active: true})

	claimer := dispatch.NewClaimer(repo, 10, 5*time.Second)
	proc := delivery.NewProcessor(repo, delivery.NewSender(2*time.Second, delivery.AllowAll), tinyBackoff, 5, tinyMargin, discardLogger())

	loopCtx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- delivery.RunLoop(loopCtx, claimer, proc, delivery.LoopOptions{
			PollInterval: 20 * time.Millisecond,
			Concurrency:  4,
			DrainTimeout: 2 * time.Second,
		}, discardLogger())
	}()

	deadline := time.Now().Add(5 * time.Second)
	var final domain.Delivery
	for time.Now().Before(deadline) {
		final, _ = repo.GetByID(ctx, del.ID)
		if final.Status == domain.DeliverySuccess {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("RunLoop: %v", err)
	}

	if final.Status != domain.DeliverySuccess {
		t.Fatalf("delivery status = %s, want success", final.Status)
	}
	if s.count() < 1 {
		t.Error("stub never received the delivery")
	}
}
