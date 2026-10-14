-- name: CreateNativeAuthCode :exec
INSERT INTO native_auth_codes (code_hash, user_id, code_challenge, redirect_uri, expires_at)
VALUES ($1, $2, $3, $4, $5);

-- name: DeleteStaleNativeAuthCodes :exec
-- 过期一天以上的授权码不再需要（重放检测只在有效期附近有意义）。
DELETE FROM native_auth_codes WHERE expires_at < sqlc.arg('before')::timestamptz;

-- name: GetNativeAuthCodeForUpdate :one
SELECT * FROM native_auth_codes WHERE code_hash = $1 FOR UPDATE;

-- name: MarkNativeAuthCodeUsed :exec
UPDATE native_auth_codes
SET used_at = sqlc.arg('now')::timestamptz, session_family_id = sqlc.arg('session_family_id'), updated_at = now()
WHERE code_hash = sqlc.arg('code_hash') AND used_at IS NULL;
