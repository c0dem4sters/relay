package postgres_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib" // database/sql driver "pgx", used by goose
	"github.com/pressly/goose/v3"
	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/c0dem4sters/relay/internal/domain"
	"github.com/c0dem4sters/relay/internal/store/postgres"
)

// newTestPool spins up a throwaway Postgres container, applies the goose
// migrations against it, and returns a ready pgxpool.Pool. It skips the test
// (rather than failing it) when no Docker provider is reachable, so the suite
// degrades gracefully on machines without Docker. The container and pool are
// torn down via t.Cleanup.
func newTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()

	// Skip cleanly when Docker is not available instead of failing the suite.
	testcontainers.SkipIfProviderIsNotHealthy(t)

	ctx := context.Background()
	ctr, err := tcpostgres.Run(ctx, "postgres:16-alpine",
		tcpostgres.WithDatabase("relay"),
		tcpostgres.WithUsername("relay"),
		tcpostgres.WithPassword("relay"),
		testcontainers.WithWaitStrategy(
			// Postgres logs the "ready" line twice: once for its temporary init
			// server, then for the real one. Wait for the second.
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(90*time.Second),
		),
	)
	if err != nil {
		t.Fatalf("start postgres container: %v", err)
	}
	t.Cleanup(func() {
		if err := ctr.Terminate(context.Background()); err != nil {
			t.Logf("terminate container: %v", err)
		}
	})

	dsn, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("connection string: %v", err)
	}

	applyMigrations(t, dsn)

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("pgxpool.New: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// applyMigrations runs `goose up` with the repo's real migration files against
// the container, so the test exercises the exact schema shipped to production.
func applyMigrations(t *testing.T, dsn string) {
	t.Helper()

	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()

	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("postgres"); err != nil {
		t.Fatalf("goose set dialect: %v", err)
	}
	if err := goose.Up(db, migrationsDir(t)); err != nil {
		t.Fatalf("goose up: %v", err)
	}
}

// migrationsDir resolves db/migrations relative to this source file, so the
// lookup does not depend on the test's working directory.
func migrationsDir(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed to locate the test source file")
	}
	return filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "db", "migrations")
}

// TestStoreRoundtrip exercises the full persistence contract against a real
// Postgres: create/read every entity, list, update, the due-delivery claim
// query, the attempt audit insert, and the ErrNotFound / delete semantics.
func TestStoreRoundtrip(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()

	tenants := postgres.NewTenantRepo(pool)
	apiKeys := postgres.NewAPIKeyRepo(pool)
	endpoints := postgres.NewEndpointRepo(pool)
	messages := postgres.NewMessageRepo(pool)
	deliveries := postgres.NewDeliveryRepo(pool)

	// --- tenant ---------------------------------------------------------------
	tenant, err := tenants.Create(ctx, domain.Tenant{Name: "Acme"})
	if err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	if tenant.ID == uuid.Nil {
		t.Fatal("create tenant: ID was not assigned by the store")
	}
	if tenant.Name != "Acme" || tenant.CreatedAt.IsZero() {
		t.Fatalf("create tenant: unexpected row %+v", tenant)
	}
	if got, err := tenants.GetByID(ctx, tenant.ID); err != nil {
		t.Fatalf("get tenant: %v", err)
	} else if got.ID != tenant.ID || got.Name != "Acme" {
		t.Fatalf("get tenant mismatch: got %+v want %+v", got, tenant)
	}

	// --- api key (auth lookup by hash) ---------------------------------------
	key, err := apiKeys.Create(ctx, domain.APIKey{TenantID: tenant.ID, KeyHash: "sha256:deadbeef"})
	if err != nil {
		t.Fatalf("create api key: %v", err)
	}
	if got, err := apiKeys.GetByHash(ctx, "sha256:deadbeef"); err != nil {
		t.Fatalf("get api key by hash: %v", err)
	} else if got.ID != key.ID || got.TenantID != tenant.ID {
		t.Fatalf("api key by hash mismatch: got %+v want %+v", got, key)
	}

	// --- endpoint create / get / list ----------------------------------------
	ep, err := endpoints.Create(ctx, domain.Endpoint{
		TenantID:   tenant.ID,
		URL:        "https://acme.test/hook",
		Secret:     "sekret",
		EventTypes: []string{"order.paid"},
		IsActive:   true,
	})
	if err != nil {
		t.Fatalf("create endpoint: %v", err)
	}
	gotEp, err := endpoints.GetByID(ctx, ep.ID)
	if err != nil {
		t.Fatalf("get endpoint: %v", err)
	}
	if gotEp.URL != "https://acme.test/hook" || gotEp.Secret != "sekret" || !gotEp.IsActive {
		t.Fatalf("get endpoint scalar mismatch: %+v", gotEp)
	}
	if len(gotEp.EventTypes) != 1 || gotEp.EventTypes[0] != "order.paid" {
		t.Fatalf("get endpoint event_types = %v, want [order.paid]", gotEp.EventTypes)
	}
	list, err := endpoints.ListByTenant(ctx, tenant.ID)
	if err != nil {
		t.Fatalf("list endpoints: %v", err)
	}
	if len(list) != 1 || list[0].ID != ep.ID {
		t.Fatalf("list endpoints = %+v, want exactly the created endpoint", list)
	}

	// --- endpoint update ------------------------------------------------------
	ep.URL = "https://acme.test/hook-v2"
	ep.IsActive = false
	ep.EventTypes = []string{"order.paid", "order.refunded"}
	updated, err := endpoints.Update(ctx, ep)
	if err != nil {
		t.Fatalf("update endpoint: %v", err)
	}
	if updated.URL != "https://acme.test/hook-v2" || updated.IsActive || len(updated.EventTypes) != 2 {
		t.Fatalf("update endpoint did not apply: %+v", updated)
	}
	if reEp, err := endpoints.GetByID(ctx, ep.ID); err != nil {
		t.Fatalf("re-get endpoint: %v", err)
	} else if reEp.URL != "https://acme.test/hook-v2" || reEp.IsActive {
		t.Fatalf("update not persisted: %+v", reEp)
	}

	// --- message create / get / idempotency lookup ---------------------------
	idemKey := "evt-123"
	payload := json.RawMessage(`{"order_id":"o1","amount":100}`)
	msg, err := messages.Create(ctx, domain.Message{
		TenantID:       tenant.ID,
		EventType:      "order.paid",
		Payload:        payload,
		IdempotencyKey: &idemKey,
	})
	if err != nil {
		t.Fatalf("create message: %v", err)
	}
	if gotMsg, err := messages.GetByID(ctx, msg.ID); err != nil {
		t.Fatalf("get message: %v", err)
	} else if gotMsg.EventType != "order.paid" || !jsonEqual(t, gotMsg.Payload, payload) {
		// jsonb normalizes (reorders keys, re-spaces), so compare semantically,
		// not byte-for-byte.
		t.Fatalf("get message mismatch: %+v", gotMsg)
	}
	if byKey, err := messages.GetByIdempotencyKey(ctx, tenant.ID, idemKey); err != nil {
		t.Fatalf("get message by idempotency key: %v", err)
	} else if byKey.ID != msg.ID {
		t.Fatalf("idempotency lookup returned wrong message: %s want %s", byKey.ID, msg.ID)
	}

	// The UNIQUE (tenant_id, idempotency_key) constraint must reject a duplicate,
	// specifically with a Postgres unique_violation (SQLSTATE 23505) -- asserting
	// the exact code stops an unrelated failure from passing this for the wrong
	// reason.
	_, dupErr := messages.Create(ctx, domain.Message{
		TenantID:       tenant.ID,
		EventType:      "order.paid",
		Payload:        payload,
		IdempotencyKey: &idemKey,
	})
	var pgErr *pgconn.PgError
	if !errors.As(dupErr, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("duplicate idempotency key: got %v, want a unique_violation (23505)", dupErr)
	}

	// --- delivery create / get / due claim / attempt audit -------------------
	del, err := deliveries.Create(ctx, domain.Delivery{MessageID: msg.ID, EndpointID: ep.ID})
	if err != nil {
		t.Fatalf("create delivery: %v", err)
	}
	if del.Status != domain.DeliveryPending || del.AttemptCount != 0 {
		t.Fatalf("new delivery defaults wrong: %+v", del)
	}
	if del.NextAttemptAt.IsZero() || del.LastStatusCode != nil || del.LastError != nil {
		t.Fatalf("new delivery should be due with no prior result: %+v", del)
	}
	if gotDel, err := deliveries.GetByID(ctx, del.ID); err != nil {
		t.Fatalf("get delivery: %v", err)
	} else if gotDel.ID != del.ID || gotDel.MessageID != msg.ID || gotDel.EndpointID != ep.ID {
		t.Fatalf("get delivery mismatch: %+v", gotDel)
	}

	due, err := deliveries.ListDue(ctx, 10)
	if err != nil {
		t.Fatalf("list due deliveries: %v", err)
	}
	if !containsDelivery(due, del.ID) {
		t.Fatalf("list due did not include the fresh pending delivery %s: %+v", del.ID, due)
	}

	att, err := deliveries.RecordAttempt(ctx, domain.DeliveryAttempt{
		DeliveryID: del.ID,
		AttemptNo:  1,
		DurationMs: 12,
	})
	if err != nil {
		t.Fatalf("record delivery attempt: %v", err)
	}
	if att.ID == uuid.Nil || att.AttemptNo != 1 || att.DurationMs != 12 {
		t.Fatalf("record attempt returned unexpected row: %+v", att)
	}
	if att.StatusCode != nil || att.Error != nil {
		t.Fatalf("transport-less attempt should have nil status/error: %+v", att)
	}

	// --- ErrNotFound contract -------------------------------------------------
	if _, err := deliveries.GetByID(ctx, uuid.New()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing delivery: got %v, want ErrNotFound", err)
	}
	if _, err := endpoints.GetByID(ctx, uuid.New()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing endpoint: got %v, want ErrNotFound", err)
	}
	if _, err := messages.GetByIdempotencyKey(ctx, tenant.ID, "no-such-key"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing idempotency key: got %v, want ErrNotFound", err)
	}

	// --- soft delete: endpoint vanishes from the API, history survives -------
	if err := endpoints.Delete(ctx, ep.ID); err != nil {
		t.Fatalf("delete endpoint: %v", err)
	}
	// A soft-deleted endpoint is invisible through the API...
	if _, err := endpoints.GetByID(ctx, ep.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("soft-deleted endpoint still visible via GetByID: %v", err)
	}
	if list, err := endpoints.ListByTenant(ctx, tenant.ID); err != nil {
		t.Fatalf("list endpoints after delete: %v", err)
	} else if len(list) != 0 {
		t.Fatalf("soft-deleted endpoint still listed: %+v", list)
	}
	// ...and immutable.
	if _, err := endpoints.Update(ctx, ep); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("soft-deleted endpoint is still updatable: %v", err)
	}
	// But its delivery (and audit trail) must survive -- that is the whole reason
	// endpoints are soft-deleted rather than hard-deleted with a FK cascade.
	if _, err := deliveries.GetByID(ctx, del.ID); err != nil {
		t.Fatalf("delivery history erased by endpoint deletion: %v", err)
	}
	// Deleting an already-deleted endpoint reports not found (0 rows affected).
	if err := endpoints.Delete(ctx, ep.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("second delete: got %v, want ErrNotFound", err)
	}
}

// jsonEqual reports whether two JSON documents are semantically equal, ignoring
// key order and whitespace (Postgres jsonb does not preserve either).
func jsonEqual(t *testing.T, a, b []byte) bool {
	t.Helper()
	var av, bv any
	if err := json.Unmarshal(a, &av); err != nil {
		t.Fatalf("unmarshal payload a: %v", err)
	}
	if err := json.Unmarshal(b, &bv); err != nil {
		t.Fatalf("unmarshal payload b: %v", err)
	}
	return reflect.DeepEqual(av, bv)
}

func containsDelivery(ds []domain.Delivery, id uuid.UUID) bool {
	for _, d := range ds {
		if d.ID == id {
			return true
		}
	}
	return false
}
