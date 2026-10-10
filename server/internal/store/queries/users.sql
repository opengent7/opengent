-- name: CreateUser :one
INSERT INTO users (id, email, name, password_hash, is_super_admin, must_change_password)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: GetUser :one
SELECT * FROM users WHERE id = $1;

-- name: GetUserByEmail :one
SELECT * FROM users WHERE lower(email) = lower($1);

-- name: CountSuperAdmins :one
SELECT count(*) FROM users WHERE is_super_admin;

-- name: RecordLoginFailure :one
-- 失败次数加一；达到阈值时锁定到 locked_until，并把计数清零重新开始。
UPDATE users
SET failed_login_count = CASE WHEN failed_login_count + 1 >= sqlc.arg('threshold')::int THEN 0 ELSE failed_login_count + 1 END,
    locked_until       = CASE WHEN failed_login_count + 1 >= sqlc.arg('threshold')::int THEN sqlc.arg('locked_until')::timestamptz ELSE locked_until END,
    updated_at         = now()
WHERE id = sqlc.arg('id')
RETURNING locked_until;

-- name: RecordLoginSuccess :exec
UPDATE users
SET failed_login_count = 0, locked_until = NULL, last_login_at = sqlc.arg('now')::timestamptz, updated_at = now()
WHERE id = sqlc.arg('id');

-- name: UpdateUserPassword :exec
UPDATE users
SET password_hash = $2, must_change_password = false, password_changed_at = $3, updated_at = now()
WHERE id = $1;

-- name: AcquireBootstrapLock :exec
-- 多副本同时首次启动时，只有一个副本创建超级管理员。
SELECT pg_advisory_xact_lock(hashtext('opengent.bootstrap_super_admin'));
