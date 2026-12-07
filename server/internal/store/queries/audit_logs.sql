-- name: InsertAuditLog :exec
INSERT INTO audit_logs (id, tenant_id, actor_type, actor_id, actor_role, ip, user_agent, action, resource_type, resource_id, params_digest, result, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13);

-- name: InsertAuditLogIdempotent :exec
-- 租户或平台作用域内的幂等审计追加（用于固定 ULID 的断连补记去重；PostgreSQL 对 ON CONFLICT 会校验 SELECT RLS 策略，因此仅在已设定租户或平台作用域的事务内调用）。
INSERT INTO audit_logs (id, tenant_id, actor_type, actor_id, actor_role, ip, user_agent, action, resource_type, resource_id, params_digest, result, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
ON CONFLICT (id) DO NOTHING;

-- name: ListAuditLogsPage :many
-- 租户内审计日志，按 (created_at, id) 倒序游标分页；筛选参数为空表示不过滤。
SELECT * FROM audit_logs
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (sqlc.narg('since')::timestamptz IS NULL OR created_at >= sqlc.narg('since'))
  AND (sqlc.narg('until')::timestamptz IS NULL OR created_at < sqlc.narg('until'))
  AND (sqlc.narg('actor_id')::text IS NULL OR actor_id = sqlc.narg('actor_id'))
  AND (sqlc.narg('action')::text IS NULL OR action = sqlc.narg('action'))
  AND (sqlc.narg('resource_type')::text IS NULL OR resource_type = sqlc.narg('resource_type'))
  AND (sqlc.narg('resource_id')::text IS NULL OR resource_id = sqlc.narg('resource_id'))
  AND (sqlc.narg('result')::text IS NULL OR result = sqlc.narg('result'))
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('page_limit');

-- name: ListPlatformAuditLogsPage :many
-- scope: platform 超级管理员分页查询跨租户审计日志。
-- 跨租户审计日志（超级管理员，平台作用域）；tenant_id 为空表示全部租户（含不属于任何租户的记录）。
SELECT * FROM audit_logs
WHERE (sqlc.narg('tenant_id')::text IS NULL OR tenant_id = sqlc.narg('tenant_id'))
  AND (sqlc.narg('since')::timestamptz IS NULL OR created_at >= sqlc.narg('since'))
  AND (sqlc.narg('until')::timestamptz IS NULL OR created_at < sqlc.narg('until'))
  AND (sqlc.narg('actor_id')::text IS NULL OR actor_id = sqlc.narg('actor_id'))
  AND (sqlc.narg('action')::text IS NULL OR action = sqlc.narg('action'))
  AND (sqlc.narg('resource_type')::text IS NULL OR resource_type = sqlc.narg('resource_type'))
  AND (sqlc.narg('resource_id')::text IS NULL OR resource_id = sqlc.narg('resource_id'))
  AND (sqlc.narg('result')::text IS NULL OR result = sqlc.narg('result'))
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('page_limit');
