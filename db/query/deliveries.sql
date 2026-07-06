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

-- name: CreateDeliveryAttempt :one
INSERT INTO delivery_attempts (delivery_id, attempt_no, status_code, error, duration_ms)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;
