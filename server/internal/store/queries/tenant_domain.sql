-- name: CreateTenantDomain :one
INSERT INTO tenant_domains (id, tenant_id, domain, verification_token, created_by)
VALUES ($1, $2, $3, $4, $5) RETURNING *;

-- name: GetTenantDomain :one
SELECT * FROM tenant_domains WHERE tenant_id = $1 AND id = $2;

-- name: ListTenantDomains :many
SELECT * FROM tenant_domains
WHERE tenant_id = $1
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (created_at, id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY created_at, id LIMIT sqlc.arg('page_limit');

-- name: VerifyTenantDomain :one
UPDATE tenant_domains SET status = 'verified', verified_at = COALESCE(verified_at, sqlc.arg('verified_at')), updated_at = now()
WHERE tenant_id = $1 AND id = $2 RETURNING *;

-- name: UpdateTenantDomain :one
UPDATE tenant_domains SET auto_join = COALESCE(sqlc.narg('auto_join'), auto_join),
    require_sso = COALESCE(sqlc.narg('require_sso'), require_sso), updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND status = 'verified' RETURNING *;

-- name: DeleteTenantDomain :one
DELETE FROM tenant_domains WHERE tenant_id = $1 AND id = $2 RETURNING *;

-- name: GetAutoJoinTenantDomain :one
SELECT * FROM tenant_domains WHERE tenant_id = $1 AND domain = $2 AND status = 'verified' AND auto_join
FOR SHARE;

-- name: GetSSORoute :one
-- scope: public 登录页按已验证邮箱域名发现租户 SSO 入口。
-- Anonymous login discovery needs an explicit platform scope, like GetTenantBySlug in SSO.loadEnabled.
-- The domain is globally unique once verified; return no private tenant configuration.
SELECT t.slug AS tenant_slug, d.require_sso FROM tenant_domains d
JOIN tenants t ON t.id = d.tenant_id
LEFT JOIN tenant_sso_providers p ON p.tenant_id = d.tenant_id
WHERE lower(d.domain) = sqlc.arg('domain') AND d.status = 'verified'
  AND ((sqlc.arg('required_only')::boolean AND d.require_sso)
       OR (NOT sqlc.arg('required_only')::boolean AND p.enabled AND t.status = 'active'));
