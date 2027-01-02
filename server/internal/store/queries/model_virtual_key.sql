-- name: LocateModelVirtualKey :one
-- scope: credential 模型网关鉴权第一段按虚拟 Key ID 定位所属租户。
SELECT id, tenant_id FROM model_virtual_keys WHERE id = sqlc.arg('id');

-- name: GetModelVirtualKeyAuthByID :one
-- scope: credential 模型网关鉴权按虚拟 Key ID 单次读取归属租户、权限快照与平台审计开关。
SELECT k.id, k.tenant_id, k.user_id, k.project_id, coalesce(k.instance_id, '')::text AS instance_id,
       k.route_group_ids, k.model_patterns, k.secret_hash, k.expires_at, k.revoked_at, k.last_used_at,
       k.budget_usd_daily, k.budget_usd_monthly, k.budget_tokens_daily, k.max_concurrency,
       t.status AS tenant_status, t.security_policy,
       p.status AS project_status,
       coalesce(u.status, '')::text AS user_status,
       coalesce(m.status, '')::text AS membership_status,
       (pm.user_id IS NOT NULL)::boolean AS in_project,
       (i.id IS NOT NULL)::boolean AS instance_found,
       coalesce(i.state, '')::text AS instance_state,
       coalesce(i.owner_id, '')::text AS instance_owner_id,
       coalesce(i.project_id, '')::text AS instance_project_id,
       coalesce((SELECT ps.model_gateway FROM platform_settings ps WHERE ps.id = 'default'), '{}'::jsonb)::jsonb AS model_gateway_settings
FROM model_virtual_keys k
JOIN tenants t ON t.id = k.tenant_id
JOIN projects p ON p.tenant_id = k.tenant_id AND p.id = k.project_id
LEFT JOIN users u ON u.id = k.user_id
LEFT JOIN memberships m ON m.tenant_id = k.tenant_id AND m.user_id = k.user_id
LEFT JOIN project_members pm ON pm.tenant_id = k.tenant_id AND pm.project_id = k.project_id AND pm.user_id = k.user_id
LEFT JOIN agent_instances i ON i.tenant_id = k.tenant_id AND i.id = k.instance_id
WHERE k.id = sqlc.arg('id');

-- name: NotifyModelGatewayCache :exec
SELECT pg_notify('og_model_gateway_cache', sqlc.arg('payload')::text);

-- name: GetModelVirtualKeyAuth :one
SELECT k.id, k.tenant_id, k.user_id, k.project_id, coalesce(k.instance_id, '')::text AS instance_id,
       k.route_group_ids, k.model_patterns, k.secret_hash, k.expires_at, k.revoked_at, k.last_used_at,
       k.budget_usd_daily, k.budget_usd_monthly, k.budget_tokens_daily, k.max_concurrency,
       t.status AS tenant_status, t.security_policy,
       p.status AS project_status,
       coalesce(u.status, '')::text AS user_status,
       coalesce(m.status, '')::text AS membership_status,
       (pm.user_id IS NOT NULL)::boolean AS in_project,
       (i.id IS NOT NULL)::boolean AS instance_found,
       coalesce(i.state, '')::text AS instance_state,
       coalesce(i.owner_id, '')::text AS instance_owner_id,
       coalesce(i.project_id, '')::text AS instance_project_id
FROM model_virtual_keys k
JOIN tenants t ON t.id = k.tenant_id
JOIN projects p ON p.tenant_id = k.tenant_id AND p.id = k.project_id
LEFT JOIN users u ON u.id = k.user_id
LEFT JOIN memberships m ON m.tenant_id = k.tenant_id AND m.user_id = k.user_id
LEFT JOIN project_members pm ON pm.tenant_id = k.tenant_id AND pm.project_id = k.project_id AND pm.user_id = k.user_id
LEFT JOIN agent_instances i ON i.tenant_id = k.tenant_id AND i.id = k.instance_id
WHERE k.tenant_id = sqlc.arg('tenant_id') AND k.id = sqlc.arg('id');

-- name: TouchModelVirtualKey :exec
UPDATE model_virtual_keys SET last_used_at = sqlc.arg('at')
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
  AND (last_used_at IS NULL OR last_used_at < sqlc.arg('at')::timestamptz - make_interval(secs => sqlc.arg('interval_seconds')::int));

-- name: CreateModelVirtualKey :one
INSERT INTO model_virtual_keys (
    id, tenant_id, user_id, project_id, instance_id, name, route_group_ids, model_patterns, secret_hash, last4,
    expires_at, created_by, created_at, updated_at,
    budget_usd_daily, budget_usd_monthly, budget_tokens_daily, max_concurrency
) VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('user_id'), sqlc.arg('project_id'), sqlc.narg('instance_id'),
    sqlc.arg('name'), sqlc.arg('route_group_ids'), sqlc.arg('model_patterns'), sqlc.arg('secret_hash'), sqlc.arg('last4'),
    sqlc.arg('expires_at'), sqlc.narg('created_by'), sqlc.arg('now'), sqlc.arg('now'),
    sqlc.narg('budget_usd_daily'), sqlc.narg('budget_usd_monthly'), sqlc.narg('budget_tokens_daily'), sqlc.narg('max_concurrency')
) RETURNING *;

-- name: CountActiveModelVirtualKeys :one
SELECT count(*) FROM model_virtual_keys
WHERE tenant_id = sqlc.arg('tenant_id') AND user_id = sqlc.arg('user_id') AND revoked_at IS NULL AND expires_at > sqlc.arg('now');

-- name: LockModelVirtualKeyQuota :exec
-- 同一成员跨项目共用租户内的上限；签发与过期 Key 轮换在计数前取事务锁，提交或回滚时自动释放。
SELECT pg_advisory_xact_lock(hashtextextended('opengent.model_virtual_keys:' || sqlc.arg('tenant_id')::text || ':' || sqlc.arg('user_id')::text, 0));

-- name: GetModelVirtualKeyForUpdate :one
SELECT * FROM model_virtual_keys WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') FOR UPDATE;

-- name: RotateModelVirtualKey :one
UPDATE model_virtual_keys SET secret_hash = sqlc.arg('secret_hash'), last4 = sqlc.arg('last4'),
    expires_at = sqlc.arg('expires_at'), rotated_at = sqlc.arg('now'), updated_at = sqlc.arg('now')
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND revoked_at IS NULL
RETURNING *;

-- name: UpdateModelVirtualKey :one
UPDATE model_virtual_keys
SET name = sqlc.arg('name'),
    instance_id = sqlc.narg('instance_id'),
    route_group_ids = sqlc.arg('route_group_ids'),
    model_patterns = sqlc.arg('model_patterns'),
    budget_usd_daily = sqlc.narg('budget_usd_daily'),
    budget_usd_monthly = sqlc.narg('budget_usd_monthly'),
    budget_tokens_daily = sqlc.narg('budget_tokens_daily'),
    max_concurrency = sqlc.narg('max_concurrency'),
    updated_at = sqlc.arg('now')
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND revoked_at IS NULL
RETURNING *;

-- name: ListActiveModelVirtualKeysWithBindings :many
SELECT * FROM model_virtual_keys
WHERE tenant_id = $1
  AND revoked_at IS NULL
  AND (cardinality(route_group_ids) > 0 OR cardinality(model_patterns) > 0)
ORDER BY id ASC;

-- name: ListActiveModelVirtualKeysWithBindingsForUpdate :many
SELECT * FROM model_virtual_keys
WHERE tenant_id = $1
  AND revoked_at IS NULL
  AND (cardinality(route_group_ids) > 0 OR cardinality(model_patterns) > 0)
ORDER BY id ASC
FOR UPDATE;

-- name: UpdateModelVirtualKeyBindings :exec
UPDATE model_virtual_keys
SET route_group_ids = sqlc.arg('route_group_ids'),
    model_patterns = sqlc.arg('model_patterns'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND revoked_at IS NULL;

-- name: UpdateModelVirtualKeyBindingsBatch :exec
WITH req AS (
    SELECT
        unnest(sqlc.arg('ids')::text[]) AS id,
        unnest(sqlc.arg('route_group_ids_json')::text[]) AS route_group_ids_json,
        unnest(sqlc.arg('model_patterns_json')::text[]) AS model_patterns_json
)
UPDATE model_virtual_keys k
SET route_group_ids = ARRAY(SELECT jsonb_array_elements_text(req.route_group_ids_json::jsonb)),
    model_patterns = ARRAY(SELECT jsonb_array_elements_text(req.model_patterns_json::jsonb)),
    updated_at = now()
FROM req
WHERE k.tenant_id = sqlc.arg('tenant_id')
  AND k.id = req.id
  AND k.revoked_at IS NULL;

-- name: RevokeModelVirtualKey :one
UPDATE model_virtual_keys SET revoked_at = sqlc.arg('now'), revoked_reason = sqlc.arg('reason'),
    revoked_by = sqlc.narg('revoked_by'), updated_at = sqlc.arg('now')
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND revoked_at IS NULL
RETURNING *;

-- name: RevokeModelVirtualKeysFor :many
UPDATE model_virtual_keys SET revoked_at = now(), revoked_reason = sqlc.arg('reason'),
    revoked_by = sqlc.narg('revoked_by'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND revoked_at IS NULL
  AND (sqlc.narg('project_id')::text IS NULL OR project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('user_id')::text IS NULL OR user_id = sqlc.narg('user_id'))
RETURNING id;

-- name: ListModelVirtualKeys :many
SELECT k.id, k.tenant_id, k.user_id, k.project_id, k.instance_id, k.name, k.route_group_ids, k.model_patterns, k.last4,
       k.expires_at, k.revoked_at, k.revoked_reason, k.rotated_at, k.last_used_at, k.created_at,
       k.budget_usd_daily, k.budget_usd_monthly, k.budget_tokens_daily, k.max_concurrency,
       coalesce(u.email, '')::text AS user_email, coalesce(u.name, '')::text AS user_name,
       p.name AS project_name
FROM model_virtual_keys k
JOIN projects p ON p.tenant_id = k.tenant_id AND p.id = k.project_id
LEFT JOIN users u ON u.id = k.user_id
WHERE k.tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('user_id')::text IS NULL OR k.user_id = sqlc.narg('user_id'))
  AND (sqlc.narg('project_id')::text IS NULL OR k.project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (k.created_at, k.id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY k.created_at DESC, k.id DESC
LIMIT sqlc.arg('page_limit');

-- name: InsertModelVirtualKeyEvent :exec
INSERT INTO model_virtual_key_events (id, tenant_id, virtual_key_id, action, actor_id, reason, created_at)
VALUES (sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.arg('virtual_key_id'), sqlc.arg('action'), sqlc.narg('actor_id'),
        sqlc.arg('reason'), coalesce(sqlc.narg('created_at')::timestamptz, now()));

-- name: InsertModelVirtualKeyEventsBatch :exec
INSERT INTO model_virtual_key_events (id, tenant_id, virtual_key_id, action, actor_id, reason, created_at)
SELECT
    unnest(sqlc.arg('ids')::text[]),
    sqlc.arg('tenant_id')::text,
    unnest(sqlc.arg('virtual_key_ids')::text[]),
    sqlc.arg('action')::text,
    sqlc.narg('actor_id')::text,
    sqlc.arg('reason')::text,
    coalesce(sqlc.narg('created_at')::timestamptz, now());

-- name: GetModelVirtualKeyView :one
SELECT k.id, k.tenant_id, k.user_id, k.project_id, k.instance_id, k.name, k.route_group_ids, k.model_patterns, k.last4,
       k.expires_at, k.revoked_at, k.revoked_reason, k.rotated_at, k.last_used_at, k.created_at,
       k.budget_usd_daily, k.budget_usd_monthly, k.budget_tokens_daily, k.max_concurrency,
       coalesce(u.email, '')::text AS user_email, coalesce(u.name, '')::text AS user_name,
       p.name AS project_name
FROM model_virtual_keys k
JOIN projects p ON p.tenant_id = k.tenant_id AND p.id = k.project_id
LEFT JOIN users u ON u.id = k.user_id
WHERE k.tenant_id = sqlc.arg('tenant_id') AND k.id = sqlc.arg('id');

-- name: CountTenantRouteGroups :one
SELECT count(*) FROM model_route_groups WHERE tenant_id = sqlc.arg('tenant_id') AND id = ANY(sqlc.arg('ids')::text[]);

-- name: LockModelKeyIssuer :one
-- 签发 / 轮换前锁定签发方的成员关系、账号与项目（FOR SHARE）：与成员停用（UPDATE memberships）、项目归档（UPDATE projects）
-- 串行，后提交的一方能看到先提交的结果——吊销在锁之后才执行，不会漏掉并发签发的 Key。
SELECT m.status AS membership_status, u.status AS user_status, p.status AS project_status,
       m.role AS tenant_role, p.model_key_issuers
FROM memberships m
JOIN users u ON u.id = m.user_id
JOIN projects p ON p.tenant_id = m.tenant_id AND p.id = sqlc.arg('project_id')
WHERE m.tenant_id = sqlc.arg('tenant_id') AND m.user_id = sqlc.arg('user_id')
FOR SHARE OF m, u, p;

-- name: LockModelKeyProjectMember :one
-- 签发方的项目成员关系（FOR SHARE，与移出项目的 DELETE 串行）。
SELECT role FROM project_members
WHERE tenant_id = sqlc.arg('tenant_id') AND project_id = sqlc.arg('project_id') AND user_id = sqlc.arg('user_id')
FOR SHARE;

-- name: LockModelKeyServiceAccount :one
-- 服务账号签发方的当前状态与 scope（FOR SHARE，与修改服务账号的 FOR UPDATE 串行）。
SELECT status, scopes FROM service_accounts WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') FOR SHARE;
