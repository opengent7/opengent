-- name: CreateAuthSession :one
INSERT INTO auth_sessions (id, family_id, user_id, refresh_token_hash, rotated_from, device, ip, user_agent, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- name: GetAuthSessionFamilyByTokenHash :one
SELECT family_id FROM auth_sessions WHERE refresh_token_hash = $1;

-- name: LockAuthSessionFamily :exec
-- 严格在任何 auth_sessions 行锁之前按 family_id 获取事务级咨询锁，串行化同一会话族的并发 Refresh 与 Bearer/Cookie Logout，避免死锁或登出逃逸。
SELECT pg_advisory_xact_lock(hashtext('auth_session_family:' || sqlc.arg('family_id')::text));

-- name: GetAuthSessionByTokenHash :one
-- 加 FOR UPDATE，使同一令牌的并发刷新串行化。
SELECT * FROM auth_sessions WHERE refresh_token_hash = $1 FOR UPDATE;

-- name: LockAuthSessionFamilyByTokenHash :one
-- 严格在任何 auth_sessions 行锁之前按 refresh_token_hash 查出 family_id 并获取事务级咨询锁，避免行锁先于咨询锁引发死锁或登出逃逸。
SELECT family_id, pg_advisory_xact_lock(hashtext('auth_session_family:' || family_id::text))
FROM auth_sessions
WHERE refresh_token_hash = $1;

-- name: GetAuthSessionWithUserByTokenHash :one
-- 加 FOR UPDATE OF s，仅锁定 auth_sessions 行并同时联查 users，避免刷新路径额外往返。
SELECT sqlc.embed(s), sqlc.embed(u)
FROM auth_sessions s JOIN users u ON u.id = s.user_id
WHERE s.refresh_token_hash = $1
FOR UPDATE OF s;

-- name: RevokeAuthSession :exec
UPDATE auth_sessions SET revoked_at = $2, updated_at = now() WHERE id = $1 AND revoked_at IS NULL;

-- name: RevokeAuthSessionFamily :execrows
UPDATE auth_sessions SET revoked_at = sqlc.arg('now')::timestamptz, updated_at = now()
WHERE family_id = sqlc.arg('family_id') AND user_id = sqlc.arg('user_id') AND revoked_at IS NULL;

-- name: RevokeOtherAuthSessionFamilies :exec
UPDATE auth_sessions SET revoked_at = sqlc.arg('now')::timestamptz, updated_at = now()
WHERE user_id = sqlc.arg('user_id') AND family_id <> sqlc.arg('keep_family_id') AND revoked_at IS NULL;

-- name: GetActiveSessionUser :one
SELECT u.*
FROM auth_sessions s JOIN users u ON u.id = s.user_id
WHERE s.family_id = sqlc.arg('family_id') AND s.user_id = sqlc.arg('user_id')
  AND s.revoked_at IS NULL AND s.expires_at > sqlc.arg('now')::timestamptz
LIMIT 1;

-- name: GetActiveSessionUserWithExpiry :one
SELECT u.*, s.expires_at AS session_expires_at
FROM auth_sessions s JOIN users u ON u.id = s.user_id
WHERE s.family_id = sqlc.arg('family_id') AND s.user_id = sqlc.arg('user_id')
  AND s.revoked_at IS NULL AND s.expires_at > sqlc.arg('now')::timestamptz
ORDER BY s.expires_at DESC
LIMIT 1;

-- name: ListActiveAuthSessions :many
SELECT s.family_id, s.device, s.ip, s.user_agent, s.expires_at,
       s.created_at AS last_used_at,
       f.created_at AS logged_in_at
FROM auth_sessions s JOIN auth_sessions f ON f.id = s.family_id
WHERE s.user_id = sqlc.arg('user_id') AND s.revoked_at IS NULL AND s.expires_at > sqlc.arg('now')::timestamptz
ORDER BY s.created_at DESC;
