-- 模型供应商（M1a 任务 B6）。

-- name: ListModelProviders :many
SELECT * FROM model_providers WHERE tenant_id = $1 ORDER BY type;

-- name: GetModelProvider :one
SELECT * FROM model_providers WHERE tenant_id = $1 AND id = $2;

-- name: CreateModelProvider :one
-- API Key 保存为租户级 api_key 密钥（secret_id），供应商不再自己保存密文（G4）。
INSERT INTO model_providers (id, tenant_id, type, name, base_url, secret_id, allowed_project_ids, models, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- name: UpdateModelProvider :one
UPDATE model_providers
SET name = coalesce(sqlc.narg('name'), name),
    base_url = coalesce(sqlc.narg('base_url'), base_url),
    secret_id = coalesce(sqlc.narg('secret_id'), secret_id),
    allowed_project_ids = coalesce(sqlc.narg('allowed_project_ids')::text[], allowed_project_ids),
    models = coalesce(sqlc.narg('models'), models),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: DeleteModelProvider :execrows
DELETE FROM model_providers WHERE tenant_id = $1 AND id = $2;


-- name: ListModelProvidersWithKeys :many
-- 供应商与其引用的密钥（实例下发配置时解密使用）。
SELECT p.*, s.value_enc AS key_enc
FROM model_providers p JOIN secrets s ON s.tenant_id = p.tenant_id AND s.id = p.secret_id
WHERE p.tenant_id = $1
ORDER BY p.type;

-- name: CountProvidersUsingSecret :one
SELECT count(*) FROM model_providers WHERE tenant_id = $1 AND secret_id = $2;

-- name: ListLegacyModelProviderKeys :many
-- 尚未迁移为密钥的旧供应商（平台作用域，控制面启动时迁移一次）。
SELECT * FROM model_providers WHERE secret_id IS NULL AND api_key_enc IS NOT NULL;

-- name: SetModelProviderSecret :exec
UPDATE model_providers SET secret_id = $3, api_key_enc = NULL, updated_at = now() WHERE tenant_id = $1 AND id = $2;
