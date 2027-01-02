-- name: InsertAuditLog :exec
INSERT INTO audit_logs (id, tenant_id, actor_type, actor_id, actor_role, ip, user_agent, action, resource_type, resource_id, params_digest, result, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13);

-- name: InsertAuditLogIdempotent :exec
-- 租户或平台作用域内的幂等审计追加（用于固定 ULID 的断连补记去重；PostgreSQL 对 ON CONFLICT 会校验 SELECT RLS 策略，因此仅在已设定租户或平台作用域的事务内调用）。
INSERT INTO audit_logs (id, tenant_id, actor_type, actor_id, actor_role, ip, user_agent, action, resource_type, resource_id, params_digest, result, created_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
ON CONFLICT (id) DO NOTHING;

-- name: InsertAuditLogsBatch :exec
INSERT INTO audit_logs (id, tenant_id, actor_type, actor_id, actor_role, ip, user_agent, action, resource_type, resource_id, params_digest, result, created_at)
SELECT
    unnest(sqlc.arg('ids')::text[]),
    nullif(unnest(sqlc.arg('tenant_ids')::text[]), ''),
    unnest(sqlc.arg('actor_types')::text[]),
    unnest(sqlc.arg('actor_ids')::text[]),
    unnest(sqlc.arg('actor_roles')::text[]),
    unnest(sqlc.arg('ips')::text[]),
    unnest(sqlc.arg('user_agents')::text[]),
    unnest(sqlc.arg('actions')::text[]),
    unnest(sqlc.arg('resource_types')::text[]),
    unnest(sqlc.arg('resource_ids')::text[]),
    unnest(sqlc.arg('params_digests')::text[])::jsonb,
    unnest(sqlc.arg('results')::text[]),
    unnest(sqlc.arg('created_ats')::timestamptz[]);

-- name: ListAuditLogsPage :many
WITH by_tenant AS (
    SELECT id, created_at FROM audit_logs
    WHERE tenant_id = sqlc.arg('tenant_id')
      AND (sqlc.narg('since')::timestamptz IS NULL OR created_at >= sqlc.narg('since'))
      AND (sqlc.narg('until')::timestamptz IS NULL OR created_at < sqlc.narg('until'))
      AND sqlc.narg('actor_id')::text IS NULL
      AND sqlc.narg('action')::text IS NULL
      AND (sqlc.narg('resource_type')::text IS NULL OR sqlc.narg('resource_id')::text IS NULL)
      AND (sqlc.narg('resource_type')::text IS NULL OR resource_type = sqlc.narg('resource_type'))
      AND (sqlc.narg('resource_id')::text IS NULL OR resource_id = sqlc.narg('resource_id'))
      AND sqlc.narg('result')::text IS NULL
      AND (sqlc.narg('before_created_at')::timestamptz IS NULL
           OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY created_at DESC, id DESC
    LIMIT sqlc.arg('page_limit')
),
by_resource AS (
    SELECT id, created_at FROM audit_logs
    WHERE sqlc.narg('resource_type')::text IS NOT NULL
      AND sqlc.narg('resource_id')::text IS NOT NULL
      AND tenant_id = sqlc.arg('tenant_id')
      AND resource_type = sqlc.narg('resource_type')
      AND resource_id = sqlc.narg('resource_id')
      AND (sqlc.narg('since')::timestamptz IS NULL OR created_at >= sqlc.narg('since'))
      AND (sqlc.narg('until')::timestamptz IS NULL OR created_at < sqlc.narg('until'))
      AND (sqlc.narg('actor_id')::text IS NULL OR actor_id = sqlc.narg('actor_id'))
      AND (sqlc.narg('action')::text IS NULL OR action = sqlc.narg('action'))
      AND (sqlc.narg('result')::text IS NULL OR result = sqlc.narg('result'))
      AND (sqlc.narg('before_created_at')::timestamptz IS NULL
           OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY created_at DESC, id DESC
    LIMIT sqlc.arg('page_limit')
),
by_action AS (
    SELECT id, created_at FROM audit_logs
    WHERE (sqlc.narg('resource_type')::text IS NULL OR sqlc.narg('resource_id')::text IS NULL)
      AND sqlc.narg('action')::text IS NOT NULL
      AND tenant_id = sqlc.arg('tenant_id')
      AND action = sqlc.narg('action')
      AND (sqlc.narg('since')::timestamptz IS NULL OR created_at >= sqlc.narg('since'))
      AND (sqlc.narg('until')::timestamptz IS NULL OR created_at < sqlc.narg('until'))
      AND (sqlc.narg('actor_id')::text IS NULL OR actor_id = sqlc.narg('actor_id'))
      AND (sqlc.narg('resource_type')::text IS NULL OR resource_type = sqlc.narg('resource_type'))
      AND (sqlc.narg('resource_id')::text IS NULL OR resource_id = sqlc.narg('resource_id'))
      AND (sqlc.narg('result')::text IS NULL OR result = sqlc.narg('result'))
      AND (sqlc.narg('before_created_at')::timestamptz IS NULL
           OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY created_at DESC, id DESC
    LIMIT sqlc.arg('page_limit')
),
by_failure AS (
    SELECT id, created_at FROM audit_logs
    WHERE (sqlc.narg('resource_type')::text IS NULL OR sqlc.narg('resource_id')::text IS NULL)
      AND sqlc.narg('action')::text IS NULL
      AND sqlc.narg('result')::text = 'failure'
      AND tenant_id = sqlc.arg('tenant_id')
      AND result = 'failure'
      AND (sqlc.narg('since')::timestamptz IS NULL OR created_at >= sqlc.narg('since'))
      AND (sqlc.narg('until')::timestamptz IS NULL OR created_at < sqlc.narg('until'))
      AND (sqlc.narg('actor_id')::text IS NULL OR actor_id = sqlc.narg('actor_id'))
      AND (sqlc.narg('resource_type')::text IS NULL OR resource_type = sqlc.narg('resource_type'))
      AND (sqlc.narg('resource_id')::text IS NULL OR resource_id = sqlc.narg('resource_id'))
      AND (sqlc.narg('before_created_at')::timestamptz IS NULL
           OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY created_at DESC, id DESC
    LIMIT sqlc.arg('page_limit')
),
by_actor AS (
    SELECT id, created_at FROM audit_logs
    WHERE (sqlc.narg('resource_type')::text IS NULL OR sqlc.narg('resource_id')::text IS NULL)
      AND sqlc.narg('action')::text IS NULL
      AND (sqlc.narg('result')::text IS NULL OR sqlc.narg('result')::text <> 'failure')
      AND sqlc.narg('actor_id')::text IS NOT NULL
      AND tenant_id = sqlc.arg('tenant_id')
      AND actor_id = sqlc.narg('actor_id')
      AND (sqlc.narg('since')::timestamptz IS NULL OR created_at >= sqlc.narg('since'))
      AND (sqlc.narg('until')::timestamptz IS NULL OR created_at < sqlc.narg('until'))
      AND (sqlc.narg('resource_type')::text IS NULL OR resource_type = sqlc.narg('resource_type'))
      AND (sqlc.narg('resource_id')::text IS NULL OR resource_id = sqlc.narg('resource_id'))
      AND (sqlc.narg('result')::text IS NULL OR result = sqlc.narg('result'))
      AND (sqlc.narg('before_created_at')::timestamptz IS NULL
           OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY created_at DESC, id DESC
    LIMIT sqlc.arg('page_limit')
),
by_result AS (
    SELECT id, created_at FROM audit_logs
    WHERE (sqlc.narg('resource_type')::text IS NULL OR sqlc.narg('resource_id')::text IS NULL)
      AND sqlc.narg('action')::text IS NULL
      AND sqlc.narg('actor_id')::text IS NULL
      AND sqlc.narg('result')::text IS NOT NULL
      AND sqlc.narg('result')::text <> 'failure'
      AND tenant_id = sqlc.arg('tenant_id')
      AND result = sqlc.narg('result')
      AND (sqlc.narg('since')::timestamptz IS NULL OR created_at >= sqlc.narg('since'))
      AND (sqlc.narg('until')::timestamptz IS NULL OR created_at < sqlc.narg('until'))
      AND (sqlc.narg('resource_type')::text IS NULL OR resource_type = sqlc.narg('resource_type'))
      AND (sqlc.narg('resource_id')::text IS NULL OR resource_id = sqlc.narg('resource_id'))
      AND (sqlc.narg('before_created_at')::timestamptz IS NULL
           OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY created_at DESC, id DESC
    LIMIT sqlc.arg('page_limit')
),
page AS (
    SELECT id, created_at FROM by_tenant
    UNION ALL
    SELECT id, created_at FROM by_resource
    UNION ALL
    SELECT id, created_at FROM by_action
    UNION ALL
    SELECT id, created_at FROM by_failure
    UNION ALL
    SELECT id, created_at FROM by_actor
    UNION ALL
    SELECT id, created_at FROM by_result
)
SELECT a.*
FROM page p
JOIN audit_logs a ON a.tenant_id = sqlc.arg('tenant_id') AND a.id = p.id
ORDER BY a.created_at DESC, a.id DESC;

-- name: ListPlatformAuditLogsPage :many
-- scope: platform 超级管理员分页查询跨租户审计日志。
WITH t_by_tenant AS (
    SELECT id, created_at FROM audit_logs
    WHERE sqlc.narg('tenant_id')::text IS NOT NULL
      AND tenant_id = sqlc.narg('tenant_id')
      AND (sqlc.narg('since')::timestamptz IS NULL OR created_at >= sqlc.narg('since'))
      AND (sqlc.narg('until')::timestamptz IS NULL OR created_at < sqlc.narg('until'))
      AND sqlc.narg('actor_id')::text IS NULL
      AND sqlc.narg('action')::text IS NULL
      AND (sqlc.narg('resource_type')::text IS NULL OR sqlc.narg('resource_id')::text IS NULL)
      AND (sqlc.narg('resource_type')::text IS NULL OR resource_type = sqlc.narg('resource_type'))
      AND (sqlc.narg('resource_id')::text IS NULL OR resource_id = sqlc.narg('resource_id'))
      AND sqlc.narg('result')::text IS NULL
      AND (sqlc.narg('before_created_at')::timestamptz IS NULL
           OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY created_at DESC, id DESC
    LIMIT sqlc.arg('page_limit')
),
t_by_resource AS (
    SELECT id, created_at FROM audit_logs
    WHERE sqlc.narg('tenant_id')::text IS NOT NULL
      AND sqlc.narg('resource_type')::text IS NOT NULL
      AND sqlc.narg('resource_id')::text IS NOT NULL
      AND tenant_id = sqlc.narg('tenant_id')
      AND resource_type = sqlc.narg('resource_type')
      AND resource_id = sqlc.narg('resource_id')
      AND (sqlc.narg('since')::timestamptz IS NULL OR created_at >= sqlc.narg('since'))
      AND (sqlc.narg('until')::timestamptz IS NULL OR created_at < sqlc.narg('until'))
      AND (sqlc.narg('actor_id')::text IS NULL OR actor_id = sqlc.narg('actor_id'))
      AND (sqlc.narg('action')::text IS NULL OR action = sqlc.narg('action'))
      AND (sqlc.narg('result')::text IS NULL OR result = sqlc.narg('result'))
      AND (sqlc.narg('before_created_at')::timestamptz IS NULL
           OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY created_at DESC, id DESC
    LIMIT sqlc.arg('page_limit')
),
t_by_action AS (
    SELECT id, created_at FROM audit_logs
    WHERE sqlc.narg('tenant_id')::text IS NOT NULL
      AND (sqlc.narg('resource_type')::text IS NULL OR sqlc.narg('resource_id')::text IS NULL)
      AND sqlc.narg('action')::text IS NOT NULL
      AND tenant_id = sqlc.narg('tenant_id')
      AND action = sqlc.narg('action')
      AND (sqlc.narg('since')::timestamptz IS NULL OR created_at >= sqlc.narg('since'))
      AND (sqlc.narg('until')::timestamptz IS NULL OR created_at < sqlc.narg('until'))
      AND (sqlc.narg('actor_id')::text IS NULL OR actor_id = sqlc.narg('actor_id'))
      AND (sqlc.narg('resource_type')::text IS NULL OR resource_type = sqlc.narg('resource_type'))
      AND (sqlc.narg('resource_id')::text IS NULL OR resource_id = sqlc.narg('resource_id'))
      AND (sqlc.narg('result')::text IS NULL OR result = sqlc.narg('result'))
      AND (sqlc.narg('before_created_at')::timestamptz IS NULL
           OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY created_at DESC, id DESC
    LIMIT sqlc.arg('page_limit')
),
t_by_failure AS (
    SELECT id, created_at FROM audit_logs
    WHERE sqlc.narg('tenant_id')::text IS NOT NULL
      AND (sqlc.narg('resource_type')::text IS NULL OR sqlc.narg('resource_id')::text IS NULL)
      AND sqlc.narg('action')::text IS NULL
      AND sqlc.narg('result')::text = 'failure'
      AND tenant_id = sqlc.narg('tenant_id')
      AND result = 'failure'
      AND (sqlc.narg('since')::timestamptz IS NULL OR created_at >= sqlc.narg('since'))
      AND (sqlc.narg('until')::timestamptz IS NULL OR created_at < sqlc.narg('until'))
      AND (sqlc.narg('actor_id')::text IS NULL OR actor_id = sqlc.narg('actor_id'))
      AND (sqlc.narg('resource_type')::text IS NULL OR resource_type = sqlc.narg('resource_type'))
      AND (sqlc.narg('resource_id')::text IS NULL OR resource_id = sqlc.narg('resource_id'))
      AND (sqlc.narg('before_created_at')::timestamptz IS NULL
           OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY created_at DESC, id DESC
    LIMIT sqlc.arg('page_limit')
),
t_by_actor AS (
    SELECT id, created_at FROM audit_logs
    WHERE sqlc.narg('tenant_id')::text IS NOT NULL
      AND (sqlc.narg('resource_type')::text IS NULL OR sqlc.narg('resource_id')::text IS NULL)
      AND sqlc.narg('action')::text IS NULL
      AND (sqlc.narg('result')::text IS NULL OR sqlc.narg('result')::text <> 'failure')
      AND sqlc.narg('actor_id')::text IS NOT NULL
      AND tenant_id = sqlc.narg('tenant_id')
      AND actor_id = sqlc.narg('actor_id')
      AND (sqlc.narg('since')::timestamptz IS NULL OR created_at >= sqlc.narg('since'))
      AND (sqlc.narg('until')::timestamptz IS NULL OR created_at < sqlc.narg('until'))
      AND (sqlc.narg('resource_type')::text IS NULL OR resource_type = sqlc.narg('resource_type'))
      AND (sqlc.narg('resource_id')::text IS NULL OR resource_id = sqlc.narg('resource_id'))
      AND (sqlc.narg('result')::text IS NULL OR result = sqlc.narg('result'))
      AND (sqlc.narg('before_created_at')::timestamptz IS NULL
           OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY created_at DESC, id DESC
    LIMIT sqlc.arg('page_limit')
),
t_by_result AS (
    SELECT id, created_at FROM audit_logs
    WHERE sqlc.narg('tenant_id')::text IS NOT NULL
      AND (sqlc.narg('resource_type')::text IS NULL OR sqlc.narg('resource_id')::text IS NULL)
      AND sqlc.narg('action')::text IS NULL
      AND sqlc.narg('actor_id')::text IS NULL
      AND sqlc.narg('result')::text IS NOT NULL
      AND sqlc.narg('result')::text <> 'failure'
      AND tenant_id = sqlc.narg('tenant_id')
      AND result = sqlc.narg('result')
      AND (sqlc.narg('since')::timestamptz IS NULL OR created_at >= sqlc.narg('since'))
      AND (sqlc.narg('until')::timestamptz IS NULL OR created_at < sqlc.narg('until'))
      AND (sqlc.narg('resource_type')::text IS NULL OR resource_type = sqlc.narg('resource_type'))
      AND (sqlc.narg('resource_id')::text IS NULL OR resource_id = sqlc.narg('resource_id'))
      AND (sqlc.narg('before_created_at')::timestamptz IS NULL
           OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY created_at DESC, id DESC
    LIMIT sqlc.arg('page_limit')
),
p_by_failure AS (
    SELECT id, created_at FROM audit_logs
    WHERE sqlc.narg('tenant_id')::text IS NULL
      AND sqlc.narg('result')::text = 'failure'
      AND result = 'failure'
      AND (sqlc.narg('since')::timestamptz IS NULL OR created_at >= sqlc.narg('since'))
      AND (sqlc.narg('until')::timestamptz IS NULL OR created_at < sqlc.narg('until'))
      AND (sqlc.narg('actor_id')::text IS NULL OR actor_id = sqlc.narg('actor_id'))
      AND (sqlc.narg('action')::text IS NULL OR action = sqlc.narg('action'))
      AND (sqlc.narg('resource_type')::text IS NULL OR resource_type = sqlc.narg('resource_type'))
      AND (sqlc.narg('resource_id')::text IS NULL OR resource_id = sqlc.narg('resource_id'))
      AND (sqlc.narg('before_created_at')::timestamptz IS NULL
           OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
    ORDER BY created_at DESC, id DESC
    LIMIT sqlc.arg('page_limit')
),
p_all AS (
    SELECT id, created_at FROM audit_logs
    WHERE sqlc.narg('tenant_id')::text IS NULL
      AND (sqlc.narg('result')::text IS NULL OR sqlc.narg('result')::text <> 'failure')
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
    LIMIT sqlc.arg('page_limit')
),
page AS (
    SELECT id, created_at FROM t_by_tenant
    UNION ALL
    SELECT id, created_at FROM t_by_resource
    UNION ALL
    SELECT id, created_at FROM t_by_action
    UNION ALL
    SELECT id, created_at FROM t_by_failure
    UNION ALL
    SELECT id, created_at FROM t_by_actor
    UNION ALL
    SELECT id, created_at FROM t_by_result
    UNION ALL
    SELECT id, created_at FROM p_by_failure
    UNION ALL
    SELECT id, created_at FROM p_all
)
SELECT a.*
FROM page p
JOIN audit_logs a ON a.id = p.id
ORDER BY a.created_at DESC, a.id DESC;
