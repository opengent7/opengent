-- 模型供应商（M1a 任务 B6）。

-- name: ListModelProviders :many
SELECT * FROM model_providers WHERE tenant_id = $1 ORDER BY type;

-- name: GetModelProvider :one
SELECT * FROM model_providers WHERE tenant_id = $1 AND id = $2;

-- name: CreateModelProvider :one
INSERT INTO model_providers (id, tenant_id, type, name, base_url, api_key_enc, api_key_last4, models, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- name: UpdateModelProvider :one
UPDATE model_providers
SET name = coalesce(sqlc.narg('name'), name),
    base_url = coalesce(sqlc.narg('base_url'), base_url),
    api_key_enc = coalesce(sqlc.narg('api_key_enc'), api_key_enc),
    api_key_last4 = coalesce(sqlc.narg('api_key_last4'), api_key_last4),
    models = coalesce(sqlc.narg('models'), models),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: DeleteModelProvider :execrows
DELETE FROM model_providers WHERE tenant_id = $1 AND id = $2;
