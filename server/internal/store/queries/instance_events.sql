-- name: ListInstanceEventsAfter :many
SELECT * FROM instance_events WHERE tenant_id = $1 AND seq > $2 ORDER BY seq LIMIT $3;

-- name: ListVisibleInstanceEventsAfter :many
-- 续传：仅读取对调用者可见的事件及涉及调用者转出所有权的记录，使同租户其他成员的事件不会挤占本人的续传上限。
WITH by_all AS (
    SELECT ie.seq FROM instance_events ie
    WHERE ie.tenant_id = sqlc.arg('tenant_id')
      AND ie.seq > sqlc.arg('after_seq')
      AND sqlc.arg('all_visible')::boolean
      AND (sqlc.arg('admin_projects')::text[] IS NULL OR true)
      AND (sqlc.arg('user_id')::text IS NULL OR true)
      AND (sqlc.arg('super_admin')::boolean IS NULL OR true)
      AND (sqlc.arg('member_projects')::text[] IS NULL OR true)
    ORDER BY ie.seq
    LIMIT sqlc.arg('max_rows')
),
by_admin AS (
    SELECT e.seq
    FROM (
        SELECT DISTINCT ap.project_id
        FROM unnest(sqlc.arg('admin_projects')::text[]) AS ap(project_id)
        WHERE NOT sqlc.arg('all_visible')::boolean
          AND coalesce(cardinality(sqlc.arg('admin_projects')::text[]), 0) > 0
    ) p
    CROSS JOIN LATERAL (
        SELECT ie.seq
        FROM instance_events ie
        WHERE ie.tenant_id = sqlc.arg('tenant_id')
          AND ie.project_id = p.project_id
          AND ie.seq > sqlc.arg('after_seq')
        ORDER BY ie.seq
        LIMIT sqlc.arg('max_rows')
    ) e
),
by_owner AS (
    SELECT ie.seq FROM instance_events ie
    WHERE NOT sqlc.arg('all_visible')::boolean
      AND (sqlc.arg('super_admin')::boolean OR coalesce(cardinality(sqlc.arg('member_projects')::text[]), 0) > 0)
      AND ie.tenant_id = sqlc.arg('tenant_id')
      AND ie.owner_id = sqlc.arg('user_id')
      AND ie.seq > sqlc.arg('after_seq')
      AND (sqlc.arg('super_admin')::boolean OR ie.project_id = ANY(sqlc.arg('member_projects')::text[]))
    ORDER BY ie.seq
    LIMIT sqlc.arg('max_rows')
),
by_prev_owner AS (
    SELECT ie.seq FROM instance_events ie
    WHERE NOT sqlc.arg('all_visible')::boolean
      AND ie.tenant_id = sqlc.arg('tenant_id')
      AND ie.previous_owner_id = sqlc.arg('user_id')
      AND ie.seq > sqlc.arg('after_seq')
    ORDER BY ie.seq
    LIMIT sqlc.arg('max_rows')
),
visible AS (
    SELECT DISTINCT u.seq
    FROM (
        SELECT a.seq FROM by_all a
        UNION ALL
        SELECT ad.seq FROM by_admin ad
        UNION ALL
        SELECT o.seq FROM by_owner o
        UNION ALL
        SELECT po.seq FROM by_prev_owner po
    ) u
    ORDER BY u.seq
    LIMIT sqlc.arg('max_rows')
)
SELECT e.*
FROM visible v
JOIN instance_events e ON e.tenant_id = sqlc.arg('tenant_id') AND e.seq = v.seq
ORDER BY e.seq;

-- name: InstanceEventExists :one
SELECT EXISTS (SELECT 1 FROM instance_events WHERE tenant_id = $1 AND seq = $2);

-- name: MaxTenantEventSeq :one
-- 当前租户在库中已提交的最大事件位置（空表返回 0），用于续传游标失效或超出当前库序列（如恢复旧备份）时重设内部续传位置。
SELECT coalesce(max(seq), 0)::bigint FROM instance_events WHERE tenant_id = $1;

-- name: PruneInstanceEvents :execrows
-- scope: platform 定期清理过期的实例事件（分批删除）。
DELETE FROM instance_events
WHERE ctid IN (SELECT sub.ctid FROM instance_events sub WHERE sub.created_at < $1 LIMIT 5000);

-- name: ListProjectRolesOfUser :many
SELECT project_id, role FROM project_members WHERE tenant_id = $1 AND user_id = $2;

-- name: EmitInstanceEvent :exec
-- 由应用发出的实例事件（instance.warning 等），与触发器使用同一个函数分配续传位置并广播。
SELECT og_emit_event(sqlc.arg('tenant_id')::text, sqlc.arg('project_id')::text, sqlc.arg('instance_id')::text,
                     sqlc.arg('owner_id')::text, sqlc.arg('type')::text, sqlc.arg('data')::jsonb);

-- name: ListInstanceEventsPage :many
SELECT * FROM instance_events
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id')
  AND (sqlc.narg('before_seq')::bigint IS NULL OR seq < sqlc.narg('before_seq')::bigint)
  AND (cardinality(sqlc.arg('types')::text[]) = 0 OR type = ANY (sqlc.arg('types')::text[]))
ORDER BY seq DESC
LIMIT sqlc.arg('page_limit');
