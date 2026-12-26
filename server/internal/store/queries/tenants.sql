-- name: CreateTenant :one
INSERT INTO tenants (id, name, slug, plan_id, default_locale, default_timezone)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: GetTenant :one
SELECT * FROM tenants WHERE id = $1;

-- name: GetTenantWithPlan :one
SELECT sqlc.embed(t), sqlc.embed(p)
FROM tenants t
JOIN plans p ON p.id = t.plan_id
WHERE t.id = $1;

-- name: GetTenantBySlug :one
SELECT * FROM tenants WHERE slug = $1;

-- name: ResolveTenantByID :one
SELECT t.id, t.slug, t.status,
       coalesce(m.role, '')::text AS role,
       coalesce(m.status, '')::text AS membership_status
FROM tenants t
LEFT JOIN memberships m ON m.tenant_id = t.id AND m.user_id = sqlc.arg('user_id')
WHERE t.id = sqlc.arg('id');

-- name: ResolveTenantBySlug :one
SELECT t.id, t.slug, t.status,
       coalesce(m.role, '')::text AS role,
       coalesce(m.status, '')::text AS membership_status
FROM tenants t
LEFT JOIN memberships m ON m.tenant_id = t.id AND m.user_id = sqlc.arg('user_id')
WHERE t.slug = sqlc.arg('slug');

-- name: ResolveServiceAccountTenantByID :one
SELECT t.id, t.slug, t.status,
       coalesce(m.role, '')::text AS role,
       coalesce(m.status, '')::text AS membership_status,
       (sa.id IS NOT NULL)::boolean AS service_account_found
FROM tenants t
LEFT JOIN memberships m ON m.tenant_id = t.id AND m.user_id = sqlc.arg('user_id')
LEFT JOIN service_accounts sa ON sa.tenant_id = t.id AND sa.id = sqlc.arg('user_id')
WHERE t.id = sqlc.arg('id');

-- name: UpdateTenantStatus :one
UPDATE tenants SET status = $2, updated_at = now() WHERE id = $1 RETURNING *;

-- name: ListTenants :many
SELECT * FROM tenants
WHERE NOT system
  AND (sqlc.narg('q')::text IS NULL OR name ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\'
       OR slug ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\')
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status'))
  AND (sqlc.narg('plan_id')::text IS NULL OR plan_id = sqlc.narg('plan_id'))
  AND (coalesce(cardinality(sqlc.arg('ids')::text[]), 0) = 0 OR id = ANY(sqlc.arg('ids')::text[]))
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (created_at, id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY created_at, id
LIMIT sqlc.arg('page_limit');

-- name: CountTenants :one
SELECT count(*) FROM tenants
WHERE NOT system
  AND (sqlc.narg('q')::text IS NULL OR name ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\'
       OR slug ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\')
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status'))
  AND (sqlc.narg('plan_id')::text IS NULL OR plan_id = sqlc.narg('plan_id'))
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
UPDATE tenants SET model_provider_auto_test = $2, updated_at = now() WHERE id = $1;

-- name: SetTenantImagePolicy :exec
UPDATE tenants SET image_policy = $2, updated_at = now() WHERE id = $1;

-- name: GetTenantSecurityPolicy :one
SELECT security_policy FROM tenants WHERE id = $1;

-- name: LockTenantSettings :exec
-- 部分更新租户设置前加行锁，串行化并发修改（同 LockPlatformSettings）。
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
SELECT * FROM tenants WHERE status = 'deleting' AND delete_after <= sqlc.arg('now') ORDER BY delete_after LIMIT 20;

-- name: DeleteTenant :execrows
DELETE FROM tenants WHERE id = $1 AND status = 'deleting';

-- name: ListTenantAdminContacts :many
SELECT u.id, u.email, u.locale FROM memberships m JOIN users u ON u.id = m.user_id
WHERE m.tenant_id = $1 AND m.role = 'tenant_admin' AND m.status = 'active' AND u.status = 'active' AND u.kind = 'human';

-- name: GetTenantAgentPackagePolicy :one
SELECT agent_package_policy FROM tenants WHERE id = $1;

-- name: LockTenantAgentPackagePolicy :one
-- 修改租户的 Agent 制品策略前加行锁读取：省略的字段保持当前值，并发的修改不能用各自读到的旧值互相覆盖。
SELECT agent_package_policy FROM tenants WHERE id = $1 FOR UPDATE;

-- name: SetTenantAgentPackagePolicy :exec
UPDATE tenants SET agent_package_policy = $2, updated_at = now() WHERE id = $1;

-- name: GetTenantT3Policy :one
SELECT t3_policy FROM tenants WHERE id = $1;

-- name: LockTenantT3Policy :one
SELECT t3_policy FROM tenants WHERE id = $1 FOR UPDATE;

-- name: SetTenantT3Policy :one
UPDATE tenants SET t3_policy = $2, updated_at = now() WHERE id = $1 RETURNING t3_policy;
