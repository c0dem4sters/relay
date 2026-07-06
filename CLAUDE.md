# CLAUDE.md — working agreement for the Relay repo

Instructions for any AI assistant (and human) working in this repository. These rules are binding. The full system design lives in [`docs/DESIGN.md`](docs/DESIGN.md) — read it before touching code.

**Relay** = a reliable webhook delivery service in Go. Postgres is the source of truth; RabbitMQ distributes delivery work; Redis handles idempotency and rate limiting. Three binaries (`api`, `dispatcher`, `worker`) from one shared core.

---

## How we build: agentic, one agent per task

Work is executed as **small, independent tasks, one subagent per task**. The orchestrator never writes a whole increment in one pass.

For every task:

1. **Test first (TDD).** Write a failing test that pins the desired behavior, watch it fail, then write the minimum code to pass it. No implementation before a failing test exists.
2. **Implement** the task, nothing more (YAGNI — build only what the current increment needs).
3. **Independent code review.** A **separate** review agent — not the one that wrote the code — reviews the diff for correctness, security, idiomatic Go, and hidden failure modes. The author agent does not review its own work.
4. **Verify findings against the code**, fix confirmed issues, re-review if the fix is non-trivial. Do not rubber-stamp; do not blindly apply review feedback either — confirm it's real first.
5. Only then commit the task.

On new execution layers (broker, dispatcher, concurrency) run an **adversarial pass**: agents actively trying to break it (double-dispatch, lost/duplicated messages, poison messages, race conditions), because happy-path review misses these.

## Git workflow

- **Branch per increment.** Feature work happens on a branch (`feat/<increment>`, e.g. `feat/mvp-core`), never directly on `main`. Merge to `main` only when the increment's Definition of Done is met (tests + lint green).
- **Commits look like a human wrote them.** Small, logical, one concern each — never one giant dump. Conventional-commit style, present tense:
  - `feat: add event ingestion endpoint`
  - `test: cover retry-until-success path`
  - `fix: prevent double-dispatch under concurrent dispatchers`
  - `docs:`, `chore:`, `refactor:`, `ci:` as appropriate.
- **Do NOT add a `Co-Authored-By: Claude` trailer or any AI-attribution to commits.** Author is the repo owner. This is the owner's explicit instruction.
- Commit incrementally as tasks complete, not all at the end.
- Never `git push`, force-push, or open PRs unless explicitly asked.

## Go conventions

- **Go 1.25+.** Standard layout: entrypoints in `cmd/`, everything else under `internal/`. (The floor is 1.25 because `pressly/goose/v3` requires it — see `docs/adr/0001-go-toolchain-version.md`.)
- **Hexagonal / ports & adapters.** `internal/domain` defines types and interfaces (ports) and imports **no** infrastructure. Adapters (`store/`, `queue/`, `cache/`) implement those ports. Dependency arrows point inward.
- **Dependency injection by hand** — wire concrete adapters in `main`, no DI framework.
- **Errors:** wrap with `fmt.Errorf("...: %w", err)`; never `panic` in library code; always propagate `context.Context`.
- **SQL:** queries via `sqlc` (`db/query/`), migrations via `goose` (`db/migrations/`), driver `pgx`. No hand-rolled string SQL in handlers, no ORM.
- **Concurrency:** worker pools use `context` for cancellation and support graceful shutdown (drain in-flight work on SIGTERM/SIGINT).
- Keep files focused. A file growing large is a signal it does too much — split by responsibility, not line count.
- English for all code, comments, docs, and commit messages.

## Testing

- **Real dependencies, not mocks.** Integration tests use `testcontainers-go` to spin up real Postgres/Redis/RabbitMQ.
- Unit tests for pure logic (backoff math, HMAC sign/verify, retry decisions) — table-driven.
- Coverage gate: `internal/` ≥ **75%**. CI blocks merge on failing tests, lint, or coverage drop.
- Every bug fix starts with a test that reproduces the bug.

## Commands (Makefile)

```
make up        # docker compose: full stack up
make down      # tear down
make test      # go test ./... against real containers
make lint      # golangci-lint + go vet
make migrate   # apply goose migrations
```

## Definition of Done (per task)

Failing test written → implementation passes it → independent review passed → lint/vet clean → committed with a human-style message on the feature branch. Increment is done when all its tasks are done and the increment DoD in `docs/DESIGN.md §12` is met, then merged to `main`.
