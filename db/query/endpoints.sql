-- name: CreateEndpoint :one
INSERT INTO endpoints (tenant_id, url, secret, event_types, is_active)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: GetEndpoint :one
SELECT *
FROM endpoints
WHERE id = $1
  AND deleted_at IS NULL;

-- name: ListEndpointsByTenant :many
SELECT *
FROM endpoints
WHERE tenant_id = $1
  AND deleted_at IS NULL
ORDER BY created_at, id;

-- name: UpdateEndpoint :one
UPDATE endpoints
SET url         = $2,
    secret      = $3,
    event_types = $4,
    is_active   = $5
WHERE id = $1
  AND deleted_at IS NULL
RETURNING *;

-- name: DeleteEndpoint :execrows
-- Soft delete: mark the row deleted instead of removing it, so the endpoint's
-- deliveries and attempt history survive. The `deleted_at IS NULL` guard makes a
-- repeat delete affect 0 rows, which the adapter reports as ErrNotFound.
UPDATE endpoints
SET deleted_at = now()
WHERE id = $1
  AND deleted_at IS NULL;
