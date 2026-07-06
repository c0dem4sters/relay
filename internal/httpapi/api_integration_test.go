package httpapi_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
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

	"github.com/c0dem4sters/relay/internal/domain"
	"github.com/c0dem4sters/relay/internal/httpapi"
	"github.com/c0dem4sters/relay/internal/ingest"
	"github.com/c0dem4sters/relay/internal/store/postgres"
)

// TestAPI drives the full HTTP layer (auth, endpoint CRUD, event ingest + fan-out,
// idempotency, IDOR, and the read endpoints) against a real Postgres. It boots a
// single container and isolates subtests by tenant, which is also exactly the
// boundary the IDOR guard defends.
func TestAPI(t *testing.T) {
	pool := newTestPool(t)
	h := newHarness(t, pool)

	t.Run("auth 401", h.testAuth401)
	t.Run("endpoint CRUD happy path", h.testEndpointCRUD)
	t.Run("IDOR guard", h.testIDOR)
	t.Run("event fan-out", h.testEventFanOut)
	t.Run("idempotent double-post", h.testIdempotentDoublePost)
	t.Run("concurrent idempotency", h.testConcurrentIdempotency)
	t.Run("read event and delivery", h.testReadEventAndDelivery)
}

// ---- subtests --------------------------------------------------------------

func (h *harness) testAuth401(t *testing.T) {
	_, key := h.seedTenant(t, "auth-tenant")

	cases := []struct {
		name    string
		headers map[string]string
	}{
		{"missing header", nil},
		{"malformed scheme", map[string]string{"Authorization": "Token " + key}},
		{"no scheme", map[string]string{"Authorization": key}},
		{"empty bearer", map[string]string{"Authorization": "Bearer "}},
		{"unknown key", map[string]string{"Authorization": "Bearer not-a-real-key"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, body := h.raw(t, http.MethodGet, "/v1/endpoints", nil, tc.headers)
			if res.StatusCode != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401 (body: %s)", res.StatusCode, body)
			}
			if code := errCode(t, body); code != "unauthorized" {
				t.Fatalf("error code = %q, want unauthorized", code)
			}
		})
	}

	// A valid key on the same route must succeed, proving 401 was about auth only.
	res, body := h.json(t, http.MethodGet, "/v1/endpoints", key, "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("valid key GET /v1/endpoints = %d, want 200 (body: %s)", res.StatusCode, body)
	}
}

func (h *harness) testEndpointCRUD(t *testing.T) {
	_, key := h.seedTenant(t, "crud-tenant")

	// Create.
	created := h.createEndpoint(t, key, map[string]any{
		"url":         "https://acme.test/hook",
		"event_types": []string{"order.paid"},
	}, http.StatusCreated)
	id := created["id"].(string)
	if created["secret"] == "" || created["secret"] == nil {
		t.Fatal("create should return a server-generated secret")
	}
	if created["is_active"] != true {
		t.Fatalf("is_active default = %v, want true", created["is_active"])
	}

	// List contains it.
	res, body := h.json(t, http.MethodGet, "/v1/endpoints", key, "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("list status = %d (body: %s)", res.StatusCode, body)
	}
	var list []map[string]any
	mustJSON(t, body, &list)
	if len(list) != 1 || list[0]["id"] != id {
		t.Fatalf("list = %s, want exactly the created endpoint", body)
	}

	// Get by id.
	res, body = h.json(t, http.MethodGet, "/v1/endpoints/"+id, key, "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("get status = %d (body: %s)", res.StatusCode, body)
	}

	// Patch: change url, event_types, deactivate.
	res, body = h.json(t, http.MethodPatch, "/v1/endpoints/"+id, key, "", map[string]any{
		"url":         "https://acme.test/hook-v2",
		"event_types": []string{"order.paid", "order.refunded"},
		"is_active":   false,
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("patch status = %d (body: %s)", res.StatusCode, body)
	}
	var patched map[string]any
	mustJSON(t, body, &patched)
	if patched["url"] != "https://acme.test/hook-v2" || patched["is_active"] != false {
		t.Fatalf("patch did not apply: %s", body)
	}
	if ets := patched["event_types"].([]any); len(ets) != 2 {
		t.Fatalf("patch event_types = %v, want 2", ets)
	}

	// Delete (soft) → 204, then gone → 404.
	res, _ = h.json(t, http.MethodDelete, "/v1/endpoints/"+id, key, "", nil)
	if res.StatusCode != http.StatusNoContent {
		t.Fatalf("delete status = %d, want 204", res.StatusCode)
	}
	res, _ = h.json(t, http.MethodGet, "/v1/endpoints/"+id, key, "", nil)
	if res.StatusCode != http.StatusNotFound {
		t.Fatalf("get after delete = %d, want 404", res.StatusCode)
	}

	// Validation: bad url and empty event_types → 400.
	h.createEndpoint(t, key, map[string]any{"url": "not a url", "event_types": []string{"x"}}, http.StatusBadRequest)
	h.createEndpoint(t, key, map[string]any{"url": "https://ok.test/h", "event_types": []string{}}, http.StatusBadRequest)
}

func (h *harness) testIDOR(t *testing.T) {
	_, keyA := h.seedTenant(t, "idor-A")
	_, keyB := h.seedTenant(t, "idor-B")

	// Tenant A creates an endpoint and an event.
	epA := h.createEndpoint(t, keyA, map[string]any{
		"url": "https://a.test/h", "event_types": []string{"order.paid"},
	}, http.StatusCreated)
	epAID := epA["id"].(string)

	evA := h.createEvent(t, keyA, "order.paid", json.RawMessage(`{"a":1}`), "", http.StatusAccepted)
	eventAID := evA["event_id"].(string)
	dels := evA["deliveries"].([]any)
	if len(dels) != 1 {
		t.Fatalf("tenant A event should have 1 delivery, got %d", len(dels))
	}
	delAID := dels[0].(map[string]any)["id"].(string)

	// Tenant B must get 404 (not 403) for every by-id route on A's resources.
	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodGet, "/v1/endpoints/" + epAID},
		{http.MethodPatch, "/v1/endpoints/" + epAID},
		{http.MethodDelete, "/v1/endpoints/" + epAID},
		{http.MethodGet, "/v1/events/" + eventAID},
		{http.MethodGet, "/v1/deliveries/" + delAID},
	} {
		var bodyObj any
		if tc.method == http.MethodPatch {
			bodyObj = map[string]any{"is_active": false}
		}
		res, body := h.json(t, tc.method, tc.path, keyB, "", bodyObj)
		if res.StatusCode != http.StatusNotFound {
			t.Fatalf("%s %s as tenant B = %d, want 404 (body: %s)", tc.method, tc.path, res.StatusCode, body)
		}
	}

	// And A's endpoint must still be intact (B's DELETE must not have removed it).
	res, _ := h.json(t, http.MethodGet, "/v1/endpoints/"+epAID, keyA, "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("tenant A's endpoint was mutated by tenant B (status %d)", res.StatusCode)
	}
}

func (h *harness) testEventFanOut(t *testing.T) {
	_, key := h.seedTenant(t, "fanout-tenant")

	// match: active + subscribed; wrongType: active but different event; inactive:
	// subscribed but off. Only match should get a delivery.
	match := h.createEndpoint(t, key, map[string]any{
		"url": "https://m.test/h", "event_types": []string{"order.paid", "order.shipped"},
	}, http.StatusCreated)
	matchID := match["id"].(string)
	h.createEndpoint(t, key, map[string]any{
		"url": "https://w.test/h", "event_types": []string{"order.refunded"},
	}, http.StatusCreated)
	h.createEndpoint(t, key, map[string]any{
		"url": "https://i.test/h", "event_types": []string{"order.paid"}, "is_active": false,
	}, http.StatusCreated)

	ev := h.createEvent(t, key, "order.paid", json.RawMessage(`{"order":"o1"}`), "", http.StatusAccepted)
	deliveries := ev["deliveries"].([]any)
	if len(deliveries) != 1 {
		t.Fatalf("fan-out produced %d deliveries, want 1 (only the matching active endpoint)", len(deliveries))
	}
	d0 := deliveries[0].(map[string]any)
	if d0["endpoint_id"] != matchID {
		t.Fatalf("delivery went to endpoint %v, want the matching one %s", d0["endpoint_id"], matchID)
	}
	if d0["status"] != string(domain.DeliveryPending) {
		t.Fatalf("delivery status = %v, want pending", d0["status"])
	}

	// Cross-check the store directly: exactly one delivery for this message.
	eventID := uuid.MustParse(ev["event_id"].(string))
	stored, err := h.deliveries.ListByMessage(context.Background(), eventID)
	if err != nil {
		t.Fatalf("ListByMessage: %v", err)
	}
	if len(stored) != 1 || stored[0].EndpointID.String() != matchID {
		t.Fatalf("store has %d deliveries, want exactly the matching endpoint's", len(stored))
	}
}

func (h *harness) testIdempotentDoublePost(t *testing.T) {
	_, key := h.seedTenant(t, "idem-tenant")
	h.createEndpoint(t, key, map[string]any{
		"url": "https://idem.test/h", "event_types": []string{"order.paid"},
	}, http.StatusCreated)

	const idemKey = "same-key-123"
	first := h.createEvent(t, key, "order.paid", json.RawMessage(`{"n":1}`), idemKey, http.StatusAccepted)
	second := h.createEvent(t, key, "order.paid", json.RawMessage(`{"n":2}`), idemKey, http.StatusAccepted)

	if first["event_id"] != second["event_id"] {
		t.Fatalf("idempotent replay returned a different event_id: %v != %v", first["event_id"], second["event_id"])
	}

	// The event's deliveries must not have been duplicated by the replay.
	eventID := uuid.MustParse(first["event_id"].(string))
	stored, err := h.deliveries.ListByMessage(context.Background(), eventID)
	if err != nil {
		t.Fatalf("ListByMessage: %v", err)
	}
	if len(stored) != 1 {
		t.Fatalf("replay duplicated deliveries: have %d, want 1", len(stored))
	}
}

func (h *harness) testConcurrentIdempotency(t *testing.T) {
	_, key := h.seedTenant(t, "concurrent-tenant")
	h.createEndpoint(t, key, map[string]any{
		"url": "https://conc.test/h", "event_types": []string{"order.paid"},
	}, http.StatusCreated)

	const idemKey = "race-key-abc"
	const n = 8
	var wg sync.WaitGroup
	ids := make([]string, n)
	codes := make([]int, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res, body := h.json(t, http.MethodPost, "/v1/events", key, idemKey, map[string]any{
				"event_type": "order.paid",
				"payload":    json.RawMessage(`{"i":` + fmt.Sprint(i) + `}`),
			})
			codes[i] = res.StatusCode
			var out map[string]any
			if res.StatusCode == http.StatusAccepted {
				mustJSON(t, body, &out)
				ids[i] = out["event_id"].(string)
			} else {
				t.Errorf("goroutine %d: status %d body %s", i, res.StatusCode, body)
			}
		}(i)
	}
	wg.Wait()

	// All submissions must resolve to the same single event id.
	for i := 1; i < n; i++ {
		if ids[i] != ids[0] {
			t.Fatalf("concurrent same-key posts returned different event_ids: %q vs %q", ids[i], ids[0])
		}
	}

	// And exactly one delivery must exist for it (no duplicate fan-out).
	eventID := uuid.MustParse(ids[0])
	stored, err := h.deliveries.ListByMessage(context.Background(), eventID)
	if err != nil {
		t.Fatalf("ListByMessage: %v", err)
	}
	if len(stored) != 1 {
		t.Fatalf("concurrent idempotency created %d deliveries, want 1", len(stored))
	}
}

func (h *harness) testReadEventAndDelivery(t *testing.T) {
	_, key := h.seedTenant(t, "read-tenant")
	ep := h.createEndpoint(t, key, map[string]any{
		"url": "https://read.test/h", "event_types": []string{"order.paid"},
	}, http.StatusCreated)
	epID := ep["id"].(string)

	ev := h.createEvent(t, key, "order.paid", json.RawMessage(`{"read":true}`), "", http.StatusAccepted)
	eventID := ev["event_id"].(string)
	delID := ev["deliveries"].([]any)[0].(map[string]any)["id"].(string)

	// GET /v1/events/{id} reflects the created state.
	res, body := h.json(t, http.MethodGet, "/v1/events/"+eventID, key, "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("get event = %d (body: %s)", res.StatusCode, body)
	}
	var eventView struct {
		ID         string `json:"id"`
		EventType  string `json:"event_type"`
		Deliveries []struct {
			ID         string `json:"id"`
			EndpointID string `json:"endpoint_id"`
			Status     string `json:"status"`
		} `json:"deliveries"`
	}
	mustJSON(t, body, &eventView)
	if eventView.ID != eventID || eventView.EventType != "order.paid" {
		t.Fatalf("event view mismatch: %s", body)
	}
	if len(eventView.Deliveries) != 1 || eventView.Deliveries[0].EndpointID != epID {
		t.Fatalf("event view deliveries wrong: %s", body)
	}

	// GET /v1/deliveries/{id} reflects the delivery with an (initially empty)
	// attempt history.
	res, body = h.json(t, http.MethodGet, "/v1/deliveries/"+delID, key, "", nil)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("get delivery = %d (body: %s)", res.StatusCode, body)
	}
	var delView struct {
		ID       string            `json:"id"`
		Status   string            `json:"status"`
		Attempts []json.RawMessage `json:"attempts"`
	}
	mustJSON(t, body, &delView)
	if delView.ID != delID || delView.Status != string(domain.DeliveryPending) {
		t.Fatalf("delivery view mismatch: %s", body)
	}
	if delView.Attempts == nil {
		t.Fatal("attempts should be an empty array, not null")
	}
	if len(delView.Attempts) != 0 {
		t.Fatalf("fresh delivery should have 0 attempts, got %d", len(delView.Attempts))
	}

	// A missing id is 404 with a JSON envelope.
	res, body = h.json(t, http.MethodGet, "/v1/events/"+uuid.NewString(), key, "", nil)
	if res.StatusCode != http.StatusNotFound || errCode(t, body) != "not_found" {
		t.Fatalf("missing event = %d / %s, want 404 not_found", res.StatusCode, body)
	}
}

// ---- harness ---------------------------------------------------------------

type harness struct {
	baseURL    string
	client     *http.Client
	tenants    domain.TenantRepository
	apiKeys    domain.APIKeyRepository
	deliveries domain.DeliveryRepository
}

func newHarness(t *testing.T, pool *pgxpool.Pool) *harness {
	t.Helper()
	tenants := postgres.NewTenantRepo(pool)
	apiKeys := postgres.NewAPIKeyRepo(pool)
	endpoints := postgres.NewEndpointRepo(pool)
	messages := postgres.NewMessageRepo(pool)
	deliveries := postgres.NewDeliveryRepo(pool)

	router := httpapi.NewRouter(httpapi.Deps{
		Logger:     slog.New(slog.NewJSONHandler(io.Discard, nil)),
		APIKeys:    apiKeys,
		Endpoints:  endpoints,
		Messages:   messages,
		Deliveries: deliveries,
		Ingest:     ingest.NewService(messages, endpoints, deliveries),
	})
	srv := httptest.NewServer(router)
	t.Cleanup(srv.Close)

	return &harness{
		baseURL:    srv.URL,
		client:     srv.Client(),
		tenants:    tenants,
		apiKeys:    apiKeys,
		deliveries: deliveries,
	}
}

// seedTenant creates a tenant and an API key for it directly via the repos, and
// returns the tenant id and the plaintext key to present in Authorization.
func (h *harness) seedTenant(t *testing.T, name string) (uuid.UUID, string) {
	t.Helper()
	ctx := context.Background()
	tenant, err := h.tenants.Create(ctx, domain.Tenant{Name: name})
	if err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	plaintext := "sk_" + uuid.NewString()
	if _, err := h.apiKeys.Create(ctx, domain.APIKey{
		TenantID: tenant.ID,
		KeyHash:  httpapi.HashAPIKey(plaintext),
	}); err != nil {
		t.Fatalf("seed api key: %v", err)
	}
	return tenant.ID, plaintext
}

// raw issues a request with explicit headers (used for the auth negative cases).
func (h *harness) raw(t *testing.T, method, path string, body []byte, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, h.baseURL+path, rdr)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := h.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	respBody, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return res, respBody
}

// json issues an authenticated JSON request. apiKey is sent as a bearer token;
// idemKey, when non-empty, is sent as Idempotency-Key; body, when non-nil, is
// marshaled as JSON.
func (h *harness) json(t *testing.T, method, path, apiKey, idemKey string, body any) (*http.Response, []byte) {
	t.Helper()
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			t.Fatalf("marshal body: %v", err)
		}
	}
	headers := map[string]string{}
	if apiKey != "" {
		headers["Authorization"] = "Bearer " + apiKey
	}
	if idemKey != "" {
		headers["Idempotency-Key"] = idemKey
	}
	if body != nil {
		headers["Content-Type"] = "application/json"
	}
	return h.raw(t, method, path, raw, headers)
}

// createEndpoint POSTs an endpoint, asserts the status, and returns the decoded
// body (as a generic map) for the success case.
func (h *harness) createEndpoint(t *testing.T, key string, body map[string]any, wantStatus int) map[string]any {
	t.Helper()
	res, respBody := h.json(t, http.MethodPost, "/v1/endpoints", key, "", body)
	if res.StatusCode != wantStatus {
		t.Fatalf("create endpoint = %d, want %d (body: %s)", res.StatusCode, wantStatus, respBody)
	}
	if wantStatus != http.StatusCreated {
		return nil
	}
	var out map[string]any
	mustJSON(t, respBody, &out)
	return out
}

// createEvent POSTs an event and asserts the status, returning the decoded body.
func (h *harness) createEvent(t *testing.T, key, eventType string, payload json.RawMessage, idemKey string, wantStatus int) map[string]any {
	t.Helper()
	res, respBody := h.json(t, http.MethodPost, "/v1/events", key, idemKey, map[string]any{
		"event_type": eventType,
		"payload":    payload,
	})
	if res.StatusCode != wantStatus {
		t.Fatalf("create event = %d, want %d (body: %s)", res.StatusCode, wantStatus, respBody)
	}
	var out map[string]any
	mustJSON(t, respBody, &out)
	return out
}

// ---- small assertion helpers ----------------------------------------------

func mustJSON(t *testing.T, body []byte, dst any) {
	t.Helper()
	if err := json.Unmarshal(body, dst); err != nil {
		t.Fatalf("decode JSON (%s): %v", body, err)
	}
}

func errCode(t *testing.T, body []byte) string {
	t.Helper()
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	mustJSON(t, body, &env)
	return env.Error.Code
}

// ---- testcontainers Postgres harness (mirrors the store integration test) --

func newTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	testcontainers.SkipIfProviderIsNotHealthy(t)

	ctx := context.Background()
	ctr, err := tcpostgres.Run(ctx, "postgres:16-alpine",
		tcpostgres.WithDatabase("relay"),
		tcpostgres.WithUsername("relay"),
		tcpostgres.WithPassword("relay"),
		testcontainers.WithWaitStrategy(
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

func migrationsDir(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed to locate the test source file")
	}
	return filepath.Join(filepath.Dir(thisFile), "..", "..", "db", "migrations")
}
