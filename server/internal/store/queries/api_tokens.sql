-- name: CreateApiToken :one
INSERT INTO api_tokens (id, user_id, name, token_hash, prefix, last4, scopes, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: ListUserApiTokens :many
SELECT * FROM api_tokens
WHERE user_id = sqlc.arg('user_id') AND revoked_at IS NULL AND expires_at > sqlc.arg('now')
ORDER BY created_at DESC;

-- name: GetActiveApiTokenByID :one
SELECT id, scopes, expires_at
FROM api_tokens
WHERE id = sqlc.arg('id') AND user_id = sqlc.arg('user_id')
  AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > sqlc.arg('now')::timestamptz);

-- name: CountUserApiTokens :one
SELECT count(*) FROM api_tokens WHERE user_id = sqlc.arg('user_id') AND revoked_at IS NULL AND expires_at > sqlc.arg('now');

-- name: RevokeApiToken :execrows
UPDATE api_tokens SET revoked_at = now(), updated_at = now()
WHERE user_id = $1 AND id = $2 AND revoked_at IS NULL;

-- name: RevokeAllUserApiTokens :execrows
UPDATE api_tokens SET revoked_at = sqlc.arg('now')::timestamptz, updated_at = now()
WHERE user_id = sqlc.arg('user_id') AND revoked_at IS NULL;

-- name: GetActiveApiTokenUser :one
SELECT t.id AS token_id, t.scopes, t.last_used_at, u.id, u.email, u.status, u.is_super_admin, u.must_change_password
FROM api_tokens t JOIN users u ON u.id = t.user_id
WHERE t.token_hash = sqlc.arg('token_hash') AND t.revoked_at IS NULL AND t.expires_at > sqlc.arg('now');

-- name: GetActiveApiTokenUserWithTenantByID :one
SELECT t.id AS token_id, t.scopes, t.last_used_at,
       u.id, u.email, u.status, u.is_super_admin, u.must_change_password,
       coalesce(tn.id, '')::text AS tenant_id,
       coalesce(tn.slug, '')::text AS tenant_slug,
       coalesce(tn.status, '')::text AS tenant_status,
       coalesce(m.role, '')::text AS role,
       coalesce(m.status, '')::text AS membership_status,
       (sa.id IS NOT NULL)::boolean AS service_account_found
FROM api_tokens t
JOIN users u ON u.id = t.user_id
LEFT JOIN tenants tn ON tn.id = sqlc.arg('tenant_id')
LEFT JOIN memberships m ON m.tenant_id = sqlc.arg('tenant_id') AND m.user_id = u.id
LEFT JOIN service_accounts sa ON sa.tenant_id = sqlc.arg('tenant_id') AND sa.id = u.id
WHERE t.token_hash = sqlc.arg('token_hash') AND t.revoked_at IS NULL AND t.expires_at > sqlc.arg('now');

-- name: TouchApiToken :exec
UPDATE api_tokens SET last_used_at = sqlc.arg('at') WHERE id = sqlc.arg('id');
