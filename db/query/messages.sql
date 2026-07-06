-- name: CreateMessage :one
INSERT INTO messages (tenant_id, event_type, payload, idempotency_key)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetMessage :one
SELECT *
FROM messages
WHERE id = $1;

-- name: GetMessageByIdempotencyKey :one
SELECT *
FROM messages
WHERE tenant_id = $1
  AND idempotency_key = $2;
