-- name: CreateDelivery :one
-- status, attempt_count, next_attempt_at, timestamps all default at the DB level:
-- a fresh delivery is 'pending' and immediately due (next_attempt_at = now()).
INSERT INTO deliveries (message_id, endpoint_id)
VALUES ($1, $2)
RETURNING *;

-- name: GetDelivery :one
SELECT *
FROM deliveries
WHERE id = $1;

-- name: ListDueDeliveries :many
-- Claim query for the dispatcher (used from Task 4): pull the oldest-due pending
-- deliveries. FOR UPDATE SKIP LOCKED lets several dispatchers run concurrently
-- without handing the same row to two of them. Meant to run inside a transaction
-- that then marks the claimed rows in_flight; on the autocommit pool it still
-- returns due rows (the row locks are simply released at statement end).
SELECT *
FROM deliveries
WHERE status = 'pending'
  AND next_attempt_at <= now()
ORDER BY next_attempt_at, id
LIMIT $1
FOR UPDATE SKIP LOCKED;

-- name: ClaimDueDeliveries :many
-- Atomic worker claim (Task 4): lease up to claim_limit due deliveries in a
-- single statement. The inner SELECT ... FOR UPDATE SKIP LOCKED picks due rows
-- and locks them so no two workers claim the same one; the outer UPDATE flips
-- them to 'in_flight', bumps updated_at, and pushes next_attempt_at out by the
-- lease. Because a due row is one whose next_attempt_at has passed AND whose
-- status is 'pending' OR 'in_flight', a worker that crashes mid-delivery leaves
-- an 'in_flight' row whose lease eventually expires and becomes due again -- so
-- this same query reclaims work abandoned by a dead worker (crash recovery).
-- The whole thing is one statement, hence atomic; RETURNING hands back the
-- claimed rows (with their prior attempt_count) for the caller to attempt.
UPDATE deliveries
SET status          = 'in_flight',
    updated_at      = now(),
    next_attempt_at = now() + make_interval(secs => sqlc.arg(lease_seconds)::double precision),
    -- attempt_count is owned by the claim: it counts *dispatches*, incremented
    -- here (not at persist time), so a worker that crashes after sending still
    -- advanced the count and the delivery eventually exhausts instead of looping.
    attempt_count   = attempt_count + 1,
    -- gen_random_uuid() is VOLATILE, so a multi-row claim mints a distinct token
    -- per row. Terminal/retry writes are fenced on this token.
    claim_token     = gen_random_uuid()
WHERE id IN (
    SELECT id
    FROM deliveries
    WHERE next_attempt_at <= now()
      AND status IN ('pending', 'in_flight')
    ORDER BY next_attempt_at, id
    FOR UPDATE SKIP LOCKED
    LIMIT sqlc.arg(claim_limit)
)
RETURNING *;

-- name: GetDeliveryDispatch :one
-- Everything a worker needs to attempt one claimed delivery, gathered in a single
-- row: the target endpoint (url/secret and whether it is active and not
-- soft-deleted) plus the source message's type and payload. The endpoint join is
-- deliberately NOT filtered on deleted_at -- the worker must SEE a soft-deleted
-- endpoint so it can refuse to deliver to it, rather than the row vanishing.
SELECT
    e.url                      AS endpoint_url,
    e.secret                   AS endpoint_secret,
    e.is_active                AS endpoint_is_active,
    (e.deleted_at IS NOT NULL)::boolean AS endpoint_deleted,
    m.event_type               AS event_type,
    m.payload                  AS payload
FROM deliveries d
JOIN endpoints e ON e.id = d.endpoint_id
JOIN messages  m ON m.id = d.message_id
WHERE d.id = sqlc.arg(delivery_id);

-- name: MarkDeliverySucceeded :execrows
-- Terminal success. Fenced on claim_token: the write only lands if this worker
-- still holds the claim it was handed. If another worker reclaimed the row (and
-- re-tokened it), 0 rows are affected and the caller drops the write. attempt_count
-- is NOT touched here -- it is owned by the claim. updated_at is bumped explicitly
-- (no ON UPDATE trigger exists on this table).
UPDATE deliveries
SET status           = 'success',
    last_status_code = sqlc.arg(status_code),
    last_error       = NULL,
    updated_at       = now()
WHERE id = sqlc.arg(id)
  AND claim_token = sqlc.arg(claim_token);

-- name: RescheduleDelivery :execrows
-- Transient failure with retry budget left: back to 'pending', push
-- next_attempt_at out by the caller-computed backoff (via the DB clock so it
-- lines up with the claim query's now() comparison), and record the last result.
-- Fenced on claim_token; attempt_count untouched (owned by the claim). updated_at
-- is bumped explicitly.
UPDATE deliveries
SET status           = 'pending',
    next_attempt_at  = now() + make_interval(secs => sqlc.arg(backoff_seconds)::double precision),
    last_status_code = sqlc.arg(status_code),
    last_error       = sqlc.arg(error),
    updated_at       = now()
WHERE id = sqlc.arg(id)
  AND claim_token = sqlc.arg(claim_token);

-- name: MarkDeliveryExhausted :execrows
-- Terminal failure (dead-letter in v0.1): retry budget spent, or the endpoint is
-- inactive/soft-deleted so no attempt is made. Fenced on claim_token; attempt_count
-- untouched (owned by the claim). Records the last result and bumps updated_at.
UPDATE deliveries
SET status           = 'exhausted',
    last_status_code = sqlc.arg(status_code),
    last_error       = sqlc.arg(error),
    updated_at       = now()
WHERE id = sqlc.arg(id)
  AND claim_token = sqlc.arg(claim_token);

-- name: ListDeliveriesByMessage :many
-- All deliveries fanned out from a single message, oldest first. Backs the event
-- status view (GET /v1/events/{id}).
SELECT *
FROM deliveries
WHERE message_id = $1
ORDER BY created_at, id;

-- name: CreateDeliveryAttempt :one
INSERT INTO delivery_attempts (delivery_id, attempt_no, status_code, error, duration_ms)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: ListDeliveryAttempts :many
-- Immutable attempt audit trail for one delivery, in attempt order. Backs the
-- delivery view (GET /v1/deliveries/{id}).
SELECT *
FROM delivery_attempts
WHERE delivery_id = $1
ORDER BY attempt_no, attempted_at, id;
