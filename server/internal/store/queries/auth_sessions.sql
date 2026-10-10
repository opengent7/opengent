-- name: CreateAuthSession :one
INSERT INTO auth_sessions (id, family_id, user_id, refresh_token_hash, rotated_from, device, ip, user_agent, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- name: GetAuthSessionByTokenHash :one
-- 加 FOR UPDATE，使同一令牌的并发刷新串行化。
SELECT * FROM auth_sessions WHERE refresh_token_hash = $1 FOR UPDATE;

-- name: RevokeAuthSession :exec
UPDATE auth_sessions SET revoked_at = $2, updated_at = now() WHERE id = $1 AND revoked_at IS NULL;

-- name: RevokeAuthSessionFamily :execrows
UPDATE auth_sessions SET revoked_at = sqlc.arg('now')::timestamptz, updated_at = now()
WHERE family_id = sqlc.arg('family_id') AND user_id = sqlc.arg('user_id') AND revoked_at IS NULL;

-- name: RevokeOtherAuthSessionFamilies :exec
UPDATE auth_sessions SET revoked_at = sqlc.arg('now')::timestamptz, updated_at = now()
WHERE user_id = sqlc.arg('user_id') AND family_id <> sqlc.arg('keep_family_id') AND revoked_at IS NULL;

-- name: GetActiveSessionUser :one
-- 校验 Access Token 时调用：登录会话仍有效（未吊销、未过期）且用户存在。
SELECT u.*
FROM auth_sessions s JOIN users u ON u.id = s.user_id
WHERE s.family_id = sqlc.arg('family_id') AND s.user_id = sqlc.arg('user_id')
  AND s.revoked_at IS NULL AND s.expires_at > sqlc.arg('now')::timestamptz
LIMIT 1;

-- name: ListActiveAuthSessions :many
-- 每次登录（family）当前有效的那一行；created_at 取该次登录首行的创建时间。
SELECT s.family_id, s.device, s.ip, s.user_agent, s.expires_at,
       s.created_at AS last_used_at,
       f.created_at AS logged_in_at
FROM auth_sessions s JOIN auth_sessions f ON f.id = s.family_id
WHERE s.user_id = sqlc.arg('user_id') AND s.revoked_at IS NULL AND s.expires_at > sqlc.arg('now')::timestamptz
ORDER BY s.created_at DESC;
