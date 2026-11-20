-- name: CreateTenant :one
INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: GetTenant :one
SELECT * FROM tenants WHERE id = $1;

-- name: GetTenantBySlug :one
SELECT * FROM tenants WHERE slug = $1;

-- name: UpdateTenantStatus :one
UPDATE tenants SET status = $2, updated_at = now() WHERE id = $1 RETURNING *;

-- name: ListTenants :many
-- 不含平台资源池的系统租户（M6 R）；q 按名称或 slug 搜索，已转义 LIKE 通配符；ids 非空时只返回这些租户。
SELECT * FROM tenants
WHERE NOT system
  AND (sqlc.narg('q')::text IS NULL OR name ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\'
       OR slug ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\')
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status'))
  AND (coalesce(cardinality(sqlc.arg('ids')::text[]), 0) = 0 OR id = ANY(sqlc.arg('ids')::text[]))
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (created_at, id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY created_at, id
LIMIT sqlc.arg('page_limit');

-- name: CountTenants :one
-- 超级管理员的租户列表总数，筛选条件与 ListTenants 相同。
SELECT count(*) FROM tenants
WHERE NOT system
  AND (sqlc.narg('q')::text IS NULL OR name ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\'
       OR slug ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\')
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status'))
  AND (coalesce(cardinality(sqlc.arg('ids')::text[]), 0) = 0 OR id = ANY(sqlc.arg('ids')::text[]));

-- name: GetDefaultPlan :one
SELECT * FROM plans WHERE is_default;

-- name: UpdateTenant :one
UPDATE tenants
SET name = coalesce(sqlc.narg('name'), name),
    default_locale = coalesce(sqlc.narg('default_locale'), default_locale),
    default_timezone = coalesce(sqlc.narg('default_timezone'), default_timezone),
    updated_at = now()
WHERE id = sqlc.arg('id')
RETURNING *;

-- name: UpdateTenantPlan :one
UPDATE tenants SET plan_id = $2, quota_overrides = $3, updated_at = now() WHERE id = $1 RETURNING *;

-- name: GetPlan :one
SELECT * FROM plans WHERE id = $1;

-- name: ListPlans :many
SELECT * FROM plans ORDER BY is_default DESC, key;

-- name: SetTenantBranding :exec
UPDATE tenants SET branding = $2, updated_at = now() WHERE id = $1;

-- name: SetTenantSecurityPolicy :exec
UPDATE tenants SET security_policy = $2, updated_at = now() WHERE id = $1;

-- name: SetTenantModelProviderAutoTest :exec
-- 模型供应商测试结果的保存与定期自动测试（第 233 项）。
UPDATE tenants SET model_provider_auto_test = $2, updated_at = now() WHERE id = $1;

-- name: SetTenantImagePolicy :exec
-- 租户镜像策略（项目镜像审批、扫描阈值与豁免，plan 6.1），由 domain.ParseImagePolicy 校验并受平台下限约束。
UPDATE tenants SET image_policy = $2, updated_at = now() WHERE id = $1;

-- name: GetTenantSecurityPolicy :one
SELECT security_policy FROM tenants WHERE id = $1;

-- name: LockTenantSettings :exec
-- 部分更新租户设置（安全策略、镜像策略等：读取当前值 → 合并 → 整体写回）前加行锁（第 330 项），与 LockPlatformSettings 相同。
SELECT id FROM tenants WHERE id = $1 FOR UPDATE;

-- name: MarkTenantDeleting :one
UPDATE tenants SET status = 'deleting', status_before_delete = status, delete_after = sqlc.arg('delete_after'), updated_at = now()
WHERE id = sqlc.arg('id') AND status IN ('active', 'suspended')
RETURNING *;

-- name: RestoreDeletingTenant :one
UPDATE tenants SET status = coalesce(status_before_delete, 'suspended'), status_before_delete = NULL, delete_after = NULL, updated_at = now()
WHERE id = $1 AND status = 'deleting' AND delete_after > sqlc.arg('now')
RETURNING *;

-- name: ListTenantsToPurge :many
-- 删除宽限期已到的租户（平台作用域的系统任务）。
SELECT * FROM tenants WHERE status = 'deleting' AND delete_after <= sqlc.arg('now') ORDER BY delete_after LIMIT 20;

-- name: DeleteTenant :execrows
DELETE FROM tenants WHERE id = $1 AND status = 'deleting';

-- name: ListTenantAdminContacts :many
SELECT u.id, u.email, u.locale FROM memberships m JOIN users u ON u.id = m.user_id
WHERE m.tenant_id = $1 AND m.role = 'tenant_admin' AND m.status = 'active' AND u.status = 'active' AND u.kind = 'human';

-- name: GetTenantAgentPackagePolicy :one
-- 租户的 Agent 制品策略（第 243、249、250 项），由 domain.ParseTenantAgentPackagePolicy 解析。
SELECT agent_package_policy FROM tenants WHERE id = $1;

-- name: LockTenantAgentPackagePolicy :one
-- 修改租户的 Agent 制品策略前加行锁读取：省略的字段保持当前值，并发的修改不能用各自读到的旧值互相覆盖。
SELECT agent_package_policy FROM tenants WHERE id = $1 FOR UPDATE;

-- name: SetTenantAgentPackagePolicy :exec
UPDATE tenants SET agent_package_policy = $2, updated_at = now() WHERE id = $1;
