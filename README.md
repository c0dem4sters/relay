# Relay

**Reliable webhook delivery service.** Accept an event over a simple REST API and Relay guarantees it reaches its destination — with retries, exponential backoff, dead-lettering, idempotency, and HMAC-signed payloads — without blocking the caller.

This is the problem companies like Svix, Hookdeck, and the webhook layers of Stripe/GitHub solve. Relay is a compact, honest implementation of that same infrastructure.

> 🚧 **Status:** in active development. Built increment by increment (see [Roadmap](#roadmap)). The design is finalized — see [`docs/DESIGN.md`](docs/DESIGN.md).

---

## The problem

When one service needs to tell another that something happened ("order paid", "file processed"), it makes an HTTP request to a URL — a *webhook*. Doing that directly is fragile:

- the receiver might be **down** or **slow** → the event is lost, or the sender hangs waiting;
- a network blip mid-request → did it arrive or not?
- an accidental resend → the receiver processes it **twice**.

Relay sits in the middle and takes on that hard part: **you hand it an event, it makes sure the event is delivered — retried on failure, delivered at-least-once with idempotency, and cryptographically signed so the receiver can trust it.**

## Architecture

Three processes built from one shared core (Go monorepo). Postgres is the source of truth; RabbitMQ distributes delivery work to a pool of workers.

```
  POST /v1/events
   (client)  ─────▶  [ api ]  ── writes event + deliveries in ONE transaction
                        │
                        ▼
                   ┌─────────┐     polling publisher (Transactional Outbox)
                   │Postgres │◀──  [ dispatcher ] ── claims due deliveries
                   │ (truth) │        │  (FOR UPDATE SKIP LOCKED)
                   └─────────┘        ▼
                        ▲        ┌──────────┐   work distribution, backpressure, DLQ
      updates status /  │        │ RabbitMQ │
      schedules retry   │        └──────────┘
                        │             │
                        │             ▼
                        └──────  [ worker ] ── HTTP POST + HMAC signature
                                      │          retry w/ backoff, or dead-letter
                                      ▼
                                receiver (customer's endpoint)

  Redis ── idempotency keys · per-tenant rate limiting · dedup
```

| Service | Responsibility | Why it's separate |
|---|---|---|
| **`api`** | accept events, validate, persist, serve status | scales with inbound traffic; light, synchronous |
| **`dispatcher`** | claim due deliveries, publish to the broker | bridges DB → broker reliably (outbox pattern) |
| **`worker`** | deliver over HTTP, sign, retry, dead-letter | scales with delivery volume; heavy, background |

### Why this design (the interesting part)

- **Postgres is the source of truth, RabbitMQ is only transport.** The database owns durable state, retry scheduling (`next_attempt_at`), and the full audit trail — things a broker handles poorly. The broker owns *fast work distribution* to horizontally-scaled workers, with backpressure via prefetch/ack and a natural dead-letter queue.
- **Transactional Outbox** guarantees no event is lost in the gap between "committed to the database" and "published to the broker".
- **At-least-once + idempotency, not "exactly-once".** True exactly-once delivery is impossible in a distributed system — Relay is honest about that and makes duplicates safe instead of pretending they can't happen.

Full rationale, data model, and API in [`docs/DESIGN.md`](docs/DESIGN.md).

## Design patterns

Hexagonal (ports & adapters) · Repository · Transactional Outbox · Competing Consumers / Worker Pool · Exponential Backoff + Jitter · Dead Letter Queue · Idempotency Key · HMAC signing + replay protection · Token-bucket rate limiting · Graceful shutdown.

## Tech stack

| Layer | Choice |
|---|---|
| Language | Go 1.25+ |
| HTTP | `net/http` + `chi` |
| Database | PostgreSQL · `pgx` · `sqlc` (type-safe SQL) · `goose` (migrations) |
| Broker | RabbitMQ (`amqp091-go`) |
| Cache / limits | Redis (`go-redis`) |
| Tests | `testing` + `testcontainers-go` (real Postgres/Redis/RabbitMQ, not mocks) |
| Container | multi-stage → distroless (~10–15 MB images) |
| Orchestration | Kubernetes (Kustomize), local `kind` |
| CI/CD | GitHub Actions — `golangci-lint`, `go vet`, tests + coverage gate, image build |

Kafka was deliberately **not** chosen: it is built for high-throughput event streaming, not for per-message retry scheduling and dead-lettering. RabbitMQ is the right tool for this job.

## Project structure

```
cmd/{api,dispatcher,worker}   entrypoints (three binaries)
internal/
  domain/      core types + ports (interfaces) — no infrastructure imports
  ingest/      event ingestion + fan-out + idempotency
  dispatch/    outbox polling publisher
  delivery/    HTTP sender, HMAC signing, backoff/retry policy
  store/       Postgres adapters (pgx + sqlc)
  queue/       RabbitMQ adapter
  cache/       Redis adapters
  httpapi/     chi handlers + middleware (auth, rate-limit, logging)
db/{migrations,query}         goose migrations + sqlc queries
deploy/{docker,compose,k8s}   Dockerfiles, compose, Kustomize manifests
test/integration/             testcontainers scenarios
```

## Quickstart

> Lands with increment 1 (v0.1). Target developer experience:

```bash
make up            # docker compose: api + dispatcher + worker + postgres + redis + rabbitmq
make test          # runs the suite against real containers (testcontainers)
make lint          # golangci-lint + go vet
```

```bash
# register an endpoint
curl -X POST localhost:8080/v1/endpoints \
  -H 'Authorization: Bearer <api_key>' \
  -d '{"url":"https://example.com/hook","event_types":["order.paid"]}'

# send an event — returns 202 immediately, delivered in the background
curl -X POST localhost:8080/v1/events \
  -H 'Authorization: Bearer <api_key>' \
  -H 'Idempotency-Key: 8f3a...' \
  -d '{"event_type":"order.paid","payload":{"order_id":123}}'
```

## Roadmap

- [ ] **v0.1 — MVP core:** API + Postgres + a worker that polls and delivers; retries via `next_attempt_at`; docker-compose; first real tests; CI.
- [ ] **v0.2 — Reliability:** RabbitMQ + dispatcher (outbox, `SKIP LOCKED`) + exponential backoff/jitter + DLQ + attempt audit.
- [ ] **v0.3 — Security & correctness:** HMAC signing + replay protection + idempotency + rate limiting + manual retry.
- [ ] **v0.4 — Production polish:** Kubernetes (kind) + Prometheus metrics + health + graceful shutdown + load smoke + docs & ADRs.

## Testing philosophy

Tests exercise **real** dependencies (Postgres, Redis, RabbitMQ) via `testcontainers-go`, not mocks — the failure paths (retry-until-success, exhaustion → dead-letter, no double-dispatch under concurrency) are where the value is, and those only mean something against real infrastructure.

## License

MIT © Alexey Hairov ([@c0dem4sters](https://github.com/c0dem4sters))
