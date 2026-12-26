-- name: LockTenantModelProviders :exec
-- 在读取旧版 model_providers 前获取租户级事务咨询锁，串行化创建、更新、删除及密钥共享判断，防止并发改址与轮换导致 bound_destination 与 base_url 脱节。
SELECT pg_advisory_xact_lock(hashtext('tenant_model_providers:' || sqlc.arg('tenant_id')::text));

-- name: ListModelProviders :many
SELECT * FROM model_providers WHERE tenant_id = $1 ORDER BY type;

-- name: ListModelProvidersWithLast4 :many
SELECT p.id, p.tenant_id, p.type, p.name, p.base_url, p.secret_id, p.allowed_project_ids, p.models,
       p.api_key_last4, p.created_by, p.credential_mode,
       p.last_test_ok, p.last_test_error_class, p.last_test_latency_ms, p.last_test_automatic, p.last_tested_at,
       p.created_at, p.updated_at,
       s.last4 AS secret_last4
FROM model_providers p
LEFT JOIN secrets s ON s.tenant_id = p.tenant_id AND s.id = p.secret_id
WHERE p.tenant_id = $1
ORDER BY p.type;

-- name: GetModelProvider :one
SELECT * FROM model_providers WHERE tenant_id = $1 AND id = $2;

-- name: GetModelProviderWithLast4 :one
SELECT p.id, p.tenant_id, p.type, p.name, p.base_url, p.secret_id, p.allowed_project_ids, p.models,
       p.api_key_last4, p.created_by, p.credential_mode,
       p.last_test_ok, p.last_test_error_class, p.last_test_latency_ms, p.last_test_automatic, p.last_tested_at,
       p.created_at, p.updated_at,
       s.last4 AS secret_last4
FROM model_providers p
LEFT JOIN secrets s ON s.tenant_id = p.tenant_id AND s.id = p.secret_id
WHERE p.tenant_id = $1 AND p.id = $2;

-- name: CreateModelProvider :one
-- 兼容期双写 api_key_enc，保持与上一版本的回退兼容。
INSERT INTO model_providers (id, tenant_id, type, name, base_url, secret_id, allowed_project_ids, models,
                             api_key_enc, api_key_last4, created_by, credential_mode)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, sqlc.arg('api_key_enc'), sqlc.arg('api_key_last4'), sqlc.arg('created_by'),
        sqlc.arg('credential_mode'))
RETURNING *;

-- name: UpdateModelProvider :one
UPDATE model_providers
SET type = coalesce(sqlc.narg('type'), type),
    name = coalesce(sqlc.narg('name'), name),
    base_url = coalesce(sqlc.narg('base_url'), base_url),
    secret_id = coalesce(sqlc.narg('secret_id'), secret_id),
    allowed_project_ids = coalesce(sqlc.narg('allowed_project_ids')::text[], allowed_project_ids),
    models = coalesce(sqlc.narg('models'), models),
    api_key_enc = coalesce(sqlc.narg('api_key_enc'), api_key_enc),
    api_key_last4 = coalesce(sqlc.narg('api_key_last4'), api_key_last4),
    credential_mode = coalesce(sqlc.narg('credential_mode'), credential_mode),
    last_test_ok = NULL, last_test_error_class = '', last_test_latency_ms = 0, last_test_automatic = false, last_tested_at = NULL,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: DeleteModelProvider :execrows
DELETE FROM model_providers WHERE tenant_id = $1 AND id = $2;

-- name: ListModelProvidersWithKeys :many
SELECT p.*, s.value_enc AS key_enc, s.allowed_project_ids AS key_allowed_project_ids,
       coalesce(s.bound_destination, '')::text AS key_bound_destination,
       coalesce(s.aad_version, 0)::smallint AS key_aad_version
FROM model_providers p LEFT JOIN secrets s ON s.tenant_id = p.tenant_id AND s.id = p.secret_id
WHERE p.tenant_id = $1
ORDER BY p.type;

-- name: CountProvidersUsingSecret :one
SELECT count(*) FROM model_providers WHERE tenant_id = $1 AND secret_id = $2;

-- name: ListModelProvidersUsingSecret :many
SELECT * FROM model_providers WHERE tenant_id = $1 AND secret_id = $2 ORDER BY id;

-- name: ListLegacyModelProviderKeys :many
-- scope: platform 控制面启动时把旧供应商的 Key 迁移为密钥。
SELECT * FROM model_providers WHERE secret_id IS NULL AND api_key_enc IS NOT NULL;

-- name: ListModelProvidersMissingLegacyKeys :many
-- scope: platform 控制面启动时修复兼容密文为空的模型供应商记录。
SELECT p.*, s.value_enc AS key_enc,
       coalesce(s.bound_destination, '')::text AS key_bound_destination,
       coalesce(s.aad_version, 0)::smallint AS key_aad_version
FROM model_providers p JOIN secrets s ON s.tenant_id = p.tenant_id AND s.id = p.secret_id
WHERE p.api_key_enc IS NULL;

-- name: SetModelProviderSecret :exec
UPDATE model_providers SET secret_id = $3, updated_at = now() WHERE tenant_id = $1 AND id = $2;

-- name: SetModelProviderLegacyKey :exec
UPDATE model_providers
SET api_key_enc = sqlc.arg('api_key_enc'), api_key_last4 = sqlc.arg('api_key_last4'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: GetModelProviderWithKey :one
SELECT p.*, s.value_enc AS key_enc, s.allowed_project_ids AS key_allowed_project_ids,
       coalesce(s.bound_destination, '')::text AS key_bound_destination,
       coalesce(s.aad_version, 0)::smallint AS key_aad_version
FROM model_providers p LEFT JOIN secrets s ON s.tenant_id = p.tenant_id AND s.id = p.secret_id
WHERE p.tenant_id = $1 AND p.id = $2;

-- name: ListDirectModelProviderIDs :many
SELECT id FROM model_providers WHERE tenant_id = $1 AND credential_mode = 'direct' ORDER BY id;

-- name: ListInstanceModelRoutes :many
SELECT g.id AS route_group_id, g.name, g.model_slug, g.allowed_project_ids, r.members_snapshot
FROM model_route_groups g
JOIN model_route_revisions r ON r.tenant_id = g.tenant_id AND r.id = g.published_revision_id
WHERE g.tenant_id = sqlc.arg('tenant_id') AND g.status = 'published'
ORDER BY g.model_slug;

-- name: RecordModelProviderTest :execrows
UPDATE model_providers
SET last_test_ok = sqlc.arg('ok'), last_test_error_class = sqlc.arg('error_class'), last_test_latency_ms = sqlc.arg('latency_ms'),
    last_test_automatic = sqlc.arg('automatic'), last_tested_at = sqlc.arg('tested_at')
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ClearModelProviderTests :exec
UPDATE model_providers
SET last_test_ok = NULL, last_test_error_class = '', last_test_latency_ms = 0, last_test_automatic = false, last_tested_at = NULL
WHERE tenant_id = $1 AND last_tested_at IS NOT NULL;

-- name: ListDueModelProviderTests :many
-- scope: platform 周期任务扫描开启自动连通性测试的到期模型供应商。
SELECT p.tenant_id, p.id
FROM model_providers p
JOIN tenants t ON t.id = p.tenant_id
WHERE t.model_provider_auto_test AND t.status = 'active'
  AND (p.last_tested_at IS NULL OR p.last_tested_at < sqlc.arg('due_before'))
ORDER BY p.last_tested_at NULLS FIRST, p.id
LIMIT sqlc.arg('page_limit');
