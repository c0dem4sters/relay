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
