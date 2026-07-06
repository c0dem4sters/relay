# ADR 0001 — Go toolchain version floor

**Status:** accepted · **Date:** 2026-07-06

## Context

The design originally targeted Go 1.23. Adding the persistence layer pulled in
`github.com/pressly/goose/v3` (v3.27+) for migrations and `testcontainers-go`
for integration tests. `goose/v3` declares `go 1.25` in its own module, which
forces our module's `go` directive to `1.25` as well — Go will not build a module
against a dependency that requires a newer language version than the module
itself declares.

## Decision

Raise the module floor to **Go 1.25**. Accept the transitive bump rather than
fight it by pinning `goose` to an older release.

## Rationale

- Migrations and real-dependency tests are core to the project's thesis ("real
  tests, not mocks"); `goose` + `testcontainers-go` are the right, mature tools
  ([[prefer-existing-tools-over-reinventing]]). Downgrading them to hold 1.23
  would trade a well-supported toolchain for churn and older, less-maintained
  releases.
- Go's backward-compatibility guarantee makes a minor-version floor bump
  low-risk: 1.25 code builds and behaves identically on newer toolchains.
- The bump is now **deliberate and documented** instead of a silent drift
  between the docs and `go.mod`.

## Consequences

- `go.mod` declares `go 1.25` (patch pinned by the forcing dependency).
- CI (Task 6) must build with Go ≥ 1.25 — use `go-version-file: go.mod` so the
  pipeline tracks the module's declared version automatically.
- Contributors need Go ≥ 1.25 locally (or `GOTOOLCHAIN=auto`, the default, which
  fetches it on demand).
- If a future dependency audit wants a lower floor, revisit by pinning `goose`
  and `testcontainers-go` to 1.23-compatible releases.
