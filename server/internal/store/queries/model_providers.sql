-- 模型供应商（M1a 任务 B6）。

-- name: ListModelProviders :many
SELECT * FROM model_providers WHERE tenant_id = $1 ORDER BY type;

-- name: GetModelProvider :one
SELECT * FROM model_providers WHERE tenant_id = $1 AND id = $2;

-- name: CreateModelProvider :one
-- 兼容期同时写 api_key_enc；上一版本仍从该列读取，后续版本再删除（G4）。
INSERT INTO model_providers (id, tenant_id, type, name, base_url, secret_id, allowed_project_ids, models,
                             api_key_enc, api_key_last4, created_by, credential_mode)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, sqlc.arg('api_key_enc'), sqlc.arg('api_key_last4'), sqlc.arg('created_by'),
        sqlc.arg('credential_mode'))
RETURNING *;

-- name: UpdateModelProvider :one
UPDATE model_providers
SET name = coalesce(sqlc.narg('name'), name),
    base_url = coalesce(sqlc.narg('base_url'), base_url),
    secret_id = coalesce(sqlc.narg('secret_id'), secret_id),
    allowed_project_ids = coalesce(sqlc.narg('allowed_project_ids')::text[], allowed_project_ids),
    models = coalesce(sqlc.narg('models'), models),
    api_key_enc = coalesce(sqlc.narg('api_key_enc'), api_key_enc),
    api_key_last4 = coalesce(sqlc.narg('api_key_last4'), api_key_last4),
    credential_mode = coalesce(sqlc.narg('credential_mode'), credential_mode),
    -- 修改后最近一次测试结果不再代表当前配置（第 233 项）。
    last_test_ok = NULL, last_test_error_class = '', last_test_latency_ms = 0, last_test_automatic = false, last_tested_at = NULL,
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: DeleteModelProvider :execrows
DELETE FROM model_providers WHERE tenant_id = $1 AND id = $2;


-- name: ListModelProvidersWithKeys :many
-- 供应商与其引用的密钥（实例下发配置时解密使用）；p.api_key_enc 只供无 secret_id 的旧记录回退。
SELECT p.*, s.value_enc AS key_enc, s.allowed_project_ids AS key_allowed_project_ids
FROM model_providers p LEFT JOIN secrets s ON s.tenant_id = p.tenant_id AND s.id = p.secret_id
WHERE p.tenant_id = $1
ORDER BY p.type;

-- name: CountProvidersUsingSecret :one
SELECT count(*) FROM model_providers WHERE tenant_id = $1 AND secret_id = $2;

-- name: ListModelProvidersUsingSecret :many
SELECT * FROM model_providers WHERE tenant_id = $1 AND secret_id = $2 ORDER BY id;

-- name: ListLegacyModelProviderKeys :many
-- scope: platform 控制面启动时把旧供应商的 Key 迁移为密钥。
-- 尚未迁移为密钥的旧供应商（平台作用域，控制面启动时迁移一次）。
SELECT * FROM model_providers WHERE secret_id IS NULL AND api_key_enc IS NOT NULL;

-- name: ListModelProvidersMissingLegacyKeys :many
-- scope: platform 控制面启动时修复兼容密文为空的模型供应商记录。
-- 已被旧 G4 代码清空兼容密文的供应商（平台作用域，启动时修复，保证上一版本可回退）。
SELECT p.*, s.value_enc AS key_enc
FROM model_providers p JOIN secrets s ON s.tenant_id = p.tenant_id AND s.id = p.secret_id
WHERE p.api_key_enc IS NULL;

-- name: SetModelProviderSecret :exec
UPDATE model_providers SET secret_id = $3, updated_at = now() WHERE tenant_id = $1 AND id = $2;

-- name: SetModelProviderLegacyKey :exec
UPDATE model_providers
SET api_key_enc = sqlc.arg('api_key_enc'), api_key_last4 = sqlc.arg('api_key_last4'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: GetModelProviderWithKey :one
-- 凭据代换端点（D-057）：按 ID 读取供应商与其引用的密钥。
SELECT p.*, s.value_enc AS key_enc, s.allowed_project_ids AS key_allowed_project_ids
FROM model_providers p LEFT JOIN secrets s ON s.tenant_id = p.tenant_id AND s.id = p.secret_id
WHERE p.tenant_id = $1 AND p.id = $2;

-- name: ListDirectModelProviderIDs :many
-- 直接注入方式的供应商（租户关闭"允许直接注入"前检查）。
SELECT id FROM model_providers WHERE tenant_id = $1 AND credential_mode = 'direct' ORDER BY id;

-- name: ListInstanceModelRoutes :many
-- 实例启动配置中的模型网关条目（M6 L）：租户已发布路由组的当前发布版本（只读不可变快照），按模型名排序。项目范围与成员的
-- 可用性由调用方按 ListModelRouteProviders 等查询的当前状态过滤，与 Gateway 解析路由时一致。
SELECT g.id AS route_group_id, g.name, g.model_slug, g.allowed_project_ids, r.members_snapshot
FROM model_route_groups g
JOIN model_route_revisions r ON r.tenant_id = g.tenant_id AND r.id = g.published_revision_id
WHERE g.tenant_id = sqlc.arg('tenant_id') AND g.status = 'published'
ORDER BY g.model_slug;

-- name: RecordModelProviderTest :execrows
-- 保存最近一次连通性测试的结果（第 233 项，只在租户开启 model_provider_auto_test 时调用）。
UPDATE model_providers
SET last_test_ok = sqlc.arg('ok'), last_test_error_class = sqlc.arg('error_class'), last_test_latency_ms = sqlc.arg('latency_ms'),
    last_test_automatic = sqlc.arg('automatic'), last_tested_at = sqlc.arg('tested_at')
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ClearModelProviderTests :exec
-- 关闭 model_provider_auto_test 时清除本租户全部测试结果。
UPDATE model_providers
SET last_test_ok = NULL, last_test_error_class = '', last_test_latency_ms = 0, last_test_automatic = false, last_tested_at = NULL
WHERE tenant_id = $1 AND last_tested_at IS NOT NULL;

-- name: ListDueModelProviderTests :many
-- scope: platform 周期任务扫描开启自动连通性测试的到期模型供应商。
-- 周期任务（平台作用域）：开启了 model_provider_auto_test 的有效租户中，从未测试或上次测试早于 due_before 的供应商。
SELECT p.tenant_id, p.id
FROM model_providers p
JOIN tenants t ON t.id = p.tenant_id
WHERE t.model_provider_auto_test AND t.status = 'active'
  AND (p.last_tested_at IS NULL OR p.last_tested_at < sqlc.arg('due_before'))
ORDER BY p.last_tested_at NULLS FIRST, p.id
LIMIT sqlc.arg('page_limit');
