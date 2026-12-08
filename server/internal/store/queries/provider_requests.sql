-- name: CreateProviderEnableRequest :one
INSERT INTO provider_enable_requests (id, tenant_id, project_id, requested_by, driver, acp_key, requested_mode, reason)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: LockProviderEnableRequest :one
SELECT * FROM provider_enable_requests
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: ListProviderEnableRequests :many
SELECT * FROM provider_enable_requests
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('project_id')::text IS NULL OR project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('requested_by')::text IS NULL OR requested_by = sqlc.narg('requested_by'))
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status'))
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('page_limit');

-- name: CountProviderEnableRequests :one
SELECT count(*) FROM provider_enable_requests
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('project_id')::text IS NULL OR project_id = sqlc.narg('project_id'))
  AND (sqlc.narg('requested_by')::text IS NULL OR requested_by = sqlc.narg('requested_by'))
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status'));

-- name: DecideProviderEnableRequest :one
UPDATE provider_enable_requests
SET status = $3,
    decided_by = $4,
    decided_at = $5,
    decision_reason = $6,
    applied_egress_rule_ids = $7,
    updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND status = 'pending'
RETURNING *;
