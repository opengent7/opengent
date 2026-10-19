-- name: CreateSignupRequest :one
INSERT INTO signup_requests (id, email, name, password_hash, tenant_name, tenant_slug, locale, token_hash, status, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'pending_email', $9)
RETURNING *;

-- name: GetSignupRequestByToken :one
SELECT * FROM signup_requests WHERE token_hash = $1 FOR UPDATE;

-- name: GetSignupRequest :one
SELECT * FROM signup_requests WHERE id = $1 FOR UPDATE;

-- name: SetSignupRequestStatus :one
UPDATE signup_requests
SET status = sqlc.arg('status'), verified_at = coalesce(verified_at, sqlc.narg('verified_at')),
    decided_at = coalesce(sqlc.narg('decided_at'), decided_at), decided_by = coalesce(sqlc.narg('decided_by'), decided_by),
    reject_reason = sqlc.arg('reject_reason'), tenant_id = coalesce(sqlc.narg('tenant_id'), tenant_id), updated_at = now()
WHERE id = sqlc.arg('id')
RETURNING *;

-- name: ListSignupRequests :many
SELECT * FROM signup_requests
WHERE (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status'))
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('page_limit');

-- name: SlugReservedBySignup :one
-- 待审批的申请占用 slug，避免两个申请都通过验证后冲突。
SELECT EXISTS (SELECT 1 FROM signup_requests WHERE tenant_slug = $1 AND status = 'pending_approval' AND id <> $2);

-- name: ListSuperAdmins :many
SELECT id, email, locale FROM users WHERE is_super_admin AND status = 'active' AND kind = 'human';

-- name: ListSelfServicePlans :many
SELECT * FROM plans WHERE self_service ORDER BY name;

-- name: GetPlanByKey :one
SELECT * FROM plans WHERE key = $1;
