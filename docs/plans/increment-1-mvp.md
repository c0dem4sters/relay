# Increment 1 — MVP core (v0.1)

Goal: a minimal but real end-to-end pipeline — accept an event over the API, persist it, fan it out to endpoints, and have a worker deliver it over HTTP with retry — no broker yet (worker polls Postgres directly). Runs via docker-compose; tests run against real Postgres via testcontainers.

Process (per [`CLAUDE.md`](../../CLAUDE.md)): one agent per task, TDD (failing test first), independent review by a second agent, human-style commit on branch `feat/mvp-core`. No `Co-Authored-By: Claude` trailer. Merge to `main` when the increment DoD is met.

Package split decided up front so the v0.2 broker split is seamless: `internal/dispatch` (claim due deliveries) is kept separate from `internal/delivery` (HTTP send + retry decision); in v0.1 the single `worker` binary drives both.

## Tasks

1. **Scaffold + config + healthz.** `internal/config` (env loading + validation, stdlib), `internal/observability` (slog JSON logger), `cmd/api` and `cmd/worker` boot with graceful shutdown and expose `GET /healthz` (200). `Makefile` (`build`, `run-*`, `test`, `lint`). Tests: config validation (table-driven), healthz handler (httptest).
2. **DB layer.** goose migrations for `tenants`, `api_keys`, `endpoints`, `messages`, `deliveries`, `delivery_attempts`; `sqlc` config; `internal/domain` types + repository ports; `internal/store/postgres` adapters (pgx + sqlc). Integration test (testcontainers Postgres): CRUD roundtrip for endpoint / message / delivery.
3. **Ingest.** API-key auth middleware (bearer, hashed keys), endpoint CRUD handlers, `POST /v1/events` with fan-out (create one `delivery` per matching active endpoint). `internal/ingest` holds the fan-out logic. Integration test: post event → deliveries created for matching endpoints; bad/missing key → 401.
4. **Delivery worker.** `internal/dispatch` (claim due deliveries: `status=pending AND next_attempt_at<=now`, `FOR UPDATE SKIP LOCKED`) + `internal/delivery` (HTTP POST to endpoint URL — plain, no HMAC yet; decide success/retry). Worker loop ties them together with graceful shutdown; on failure sets `next_attempt_at = now + backoff`, on 2xx marks success; records `delivery_attempts`. Integration test: delivered to a stub HTTP server; stub returns 500 then 200 → delivered on 2nd attempt.
5. **Compose + e2e.** Multi-stage Dockerfiles (`api`, `worker`) → distroless; `deploy/compose/docker-compose.yml` (api + worker + postgres); `make up`/`make down`/`make migrate`. End-to-end smoke: compose up → curl create-endpoint + send-event → local stub receives the delivery.
6. **CI.** `.github/workflows/ci.yml`: `golangci-lint`, `go vet`, `go test ./...` (testcontainers), build images, coverage gate on `internal/` ≥ 75%.

## Review carry-forward (raised in earlier tasks, must be honored later)

- **Task 3 — enforce tenant ownership (IDOR guard).** Repo getters/update/delete key on `id` only. The HTTP layer MUST check the resource's `tenant_id` matches the authenticated tenant, or a tenant can read/mutate another's resources by guessing a UUID. (From Task 2 review, Minor 4.)
- **Task 4 — transactional claim of due deliveries.** `ListDueDeliveries` (`FOR UPDATE SKIP LOCKED`) gives no real mutual exclusion on an autocommit pool. Task 4 must claim-then-mark-`in_flight` in one transaction (ideally a single `UPDATE ... WHERE id IN (SELECT ... FOR UPDATE SKIP LOCKED) RETURNING`), or double-dispatch is possible. Run the adversarial pass here. (Task 2 review, Minor 3.)
- **Task 4 — maintain `deliveries.updated_at`.** No `ON UPDATE` trigger exists; every status/attempt update must set `updated_at = now()` explicitly. (Task 2 review, Nit 5.)
- **Task 4 — delivery join must skip deleted/inactive endpoints.** Endpoints are soft-deleted (`deleted_at`); the worker must not deliver to a soft-deleted or inactive endpoint.
- **Task 4 — SSRF guard (MANDATORY, becomes Critical if skipped).** Endpoint URLs are attacker-controlled; the worker's HTTP client must use a custom `DialContext` that resolves the host and refuses to connect to loopback / link-local (`169.254.0.0/16`, incl. cloud metadata `169.254.169.254`) / private / unspecified IPs, and must suppress redirects (`CheckRedirect` → error). A register-time string check cannot stop DNS rebinding, so the control lives at request time. (Task 3 review, IMPORTANT-1.)

## Carry-forward to Increment 2 (outbox / reliability)

- **Atomic message + fan-out (transaction seam).** `ingest.Accept` currently writes the `message` and each `delivery` in separate autocommits; DESIGN §3/§4 require them in ONE transaction. The outbox increment introduces the transaction seam (`Queries.WithTx`) — apply it so message + all deliveries commit atomically. Until then: a crash mid-fan-out can partially deliver, and a concurrent idempotency-loser can under-report its delivery list in the 202. When atomicity lands, add a test asserting each concurrent submitter's response delivery-list is complete. (Task 3 review, IMPORTANT-2.) Task 4's claim-then-mark-`in_flight` needs the same transaction seam, so build it there.

## Definition of Done (v0.1)

`docker compose up` → send an event → it is delivered to a stub, with a retry on transient failure. `make test` green against real Postgres. `go vet` + lint clean. All six tasks committed as small human-style commits on `feat/mvp-core`, then merged to `main`.
