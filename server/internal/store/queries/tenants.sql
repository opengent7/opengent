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
SELECT * FROM tenants
WHERE (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (created_at, id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY created_at, id
LIMIT sqlc.arg('page_limit');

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

-- name: GetTenantSecurityPolicy :one
SELECT security_policy FROM tenants WHERE id = $1;
