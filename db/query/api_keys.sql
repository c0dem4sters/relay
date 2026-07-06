-- name: CreateAPIKey :one
INSERT INTO api_keys (tenant_id, key_hash)
VALUES ($1, $2)
RETURNING *;

-- name: GetAPIKeyByHash :one
SELECT *
FROM api_keys
WHERE key_hash = $1;
