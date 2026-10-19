-- name: CreateApiToken :one
INSERT INTO api_tokens (id, user_id, name, token_hash, prefix, last4, scopes, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: ListUserApiTokens :many
-- 用户有效（未吊销、未过期）的 API Token。
SELECT * FROM api_tokens
WHERE user_id = sqlc.arg('user_id') AND revoked_at IS NULL AND expires_at > sqlc.arg('now')
ORDER BY created_at DESC;

-- name: CountUserApiTokens :one
SELECT count(*) FROM api_tokens WHERE user_id = sqlc.arg('user_id') AND revoked_at IS NULL AND expires_at > sqlc.arg('now');

-- name: RevokeApiToken :execrows
UPDATE api_tokens SET revoked_at = now(), updated_at = now()
WHERE user_id = $1 AND id = $2 AND revoked_at IS NULL;

-- name: GetActiveApiTokenUser :one
-- 认证时调用：Token 有效（未吊销、未过期）且用户存在。
SELECT t.id AS token_id, t.scopes, t.last_used_at, u.id, u.email, u.status, u.is_super_admin, u.must_change_password
FROM api_tokens t JOIN users u ON u.id = t.user_id
WHERE t.token_hash = sqlc.arg('token_hash') AND t.revoked_at IS NULL AND t.expires_at > sqlc.arg('now');

-- name: TouchApiToken :exec
UPDATE api_tokens SET last_used_at = sqlc.arg('at') WHERE id = sqlc.arg('id');

-- name: RevokeUserApiTokens :exec
-- 账号停用时吊销该用户的全部 API Token。
UPDATE api_tokens SET revoked_at = now(), updated_at = now() WHERE user_id = $1 AND revoked_at IS NULL;
