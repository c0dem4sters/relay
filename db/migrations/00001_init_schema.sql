-- +goose Up
-- Initial Relay schema. gen_random_uuid() is part of Postgres core since 13, so
-- no extension is required. Times are timestamptz (UTC), payloads are jsonb, and
-- an endpoint's event-type subscription is a text[].

CREATE TABLE tenants (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

-- API keys are stored as a hash only; the plaintext key is shown once at creation
-- and never persisted. key_hash is globally unique so auth is a single index probe.
CREATE TABLE api_keys (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id  uuid        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    key_hash   text        NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_api_keys_tenant_id ON api_keys (tenant_id);

-- A delivery target. secret signs outgoing webhooks (HMAC, later increment).
-- event_types is the allow-list of event types this endpoint is subscribed to.
-- Endpoints are soft-deleted (deleted_at set) rather than hard-deleted, so that
-- deleting one never erases its delivery history (a headline product feature).
-- A non-NULL deleted_at makes the endpoint invisible and immutable via the API.
CREATE TABLE endpoints (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id   uuid        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    url         text        NOT NULL,
    secret      text        NOT NULL,
    event_types text[]      NOT NULL DEFAULT '{}',
    is_active   boolean     NOT NULL DEFAULT true,
    created_at  timestamptz NOT NULL DEFAULT now(),
    deleted_at  timestamptz
);
CREATE INDEX idx_endpoints_tenant_id ON endpoints (tenant_id);

-- An accepted event (one per client submission). idempotency_key is optional; the
-- UNIQUE (tenant_id, idempotency_key) constraint dedupes repeated submissions.
-- NULL keys are distinct under a UNIQUE constraint in Postgres, so events sent
-- without a key are never deduplicated against each other -- intended.
CREATE TABLE messages (
    id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id       uuid        NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    event_type      text        NOT NULL,
    payload         jsonb       NOT NULL,
    idempotency_key text,
    created_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, idempotency_key)
);

-- One delivery = one (message x endpoint) pair. This table doubles as the durable
-- work queue for the MVP: rows with status='pending' AND next_attempt_at<=now()
-- are "due". The (status, next_attempt_at) index is the hot path for claiming them.
CREATE TABLE deliveries (
    id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    message_id       uuid        NOT NULL REFERENCES messages (id) ON DELETE CASCADE,
    endpoint_id      uuid        NOT NULL REFERENCES endpoints (id) ON DELETE CASCADE,
    status           text        NOT NULL DEFAULT 'pending'
        CHECK (status IN ('pending', 'in_flight', 'success', 'exhausted')),
    attempt_count    integer     NOT NULL DEFAULT 0,
    next_attempt_at  timestamptz NOT NULL DEFAULT now(),
    last_status_code integer,
    last_error       text,
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    -- Fencing token: rewritten to a fresh uuid every time a worker claims the row
    -- (see ClaimDueDeliveries). Terminal/retry writes are fenced on it, so a stale
    -- worker whose lease was reclaimed cannot clobber the row a new worker now owns.
    -- NULL until first claimed.
    claim_token      uuid
);
CREATE INDEX idx_deliveries_status_next_attempt_at ON deliveries (status, next_attempt_at);

-- Immutable audit trail: one row per HTTP attempt against a delivery. status_code
-- and error are nullable because a transport failure (timeout/DNS) yields neither.
CREATE TABLE delivery_attempts (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    delivery_id  uuid        NOT NULL REFERENCES deliveries (id) ON DELETE CASCADE,
    attempt_no   integer     NOT NULL,
    status_code  integer,
    error        text,
    duration_ms  integer     NOT NULL,
    attempted_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_delivery_attempts_delivery_id ON delivery_attempts (delivery_id);

-- +goose Down
DROP TABLE IF EXISTS delivery_attempts;
DROP TABLE IF EXISTS deliveries;
DROP TABLE IF EXISTS messages;
DROP TABLE IF EXISTS endpoints;
DROP TABLE IF EXISTS api_keys;
DROP TABLE IF EXISTS tenants;
