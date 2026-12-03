-- name: ListInstanceEventsAfter :many
-- 续传：租户内 seq 之后的事件（可见范围由调用方按项目与所有者过滤）。
SELECT * FROM instance_events WHERE tenant_id = $1 AND seq > $2 ORDER BY seq LIMIT $3;

-- name: ListVisibleInstanceEventsAfter :many
-- 续传：仅读取对调用者可见的事件及涉及调用者转出所有权的记录，使同租户其他成员的事件不会挤占本人的续传上限。
SELECT * FROM instance_events
WHERE tenant_id = sqlc.arg('tenant_id')
  AND seq > sqlc.arg('after_seq')
  AND (
    sqlc.arg('all_visible')::boolean
    OR project_id = ANY(sqlc.arg('admin_projects')::text[])
    OR (owner_id = sqlc.arg('user_id') AND (sqlc.arg('super_admin')::boolean OR project_id = ANY(sqlc.arg('member_projects')::text[])))
    OR previous_owner_id = sqlc.arg('user_id')
  )
ORDER BY seq
LIMIT sqlc.arg('max_rows');

-- name: InstanceEventExists :one
-- 续传位置是否仍在保留期内。
SELECT EXISTS (SELECT 1 FROM instance_events WHERE tenant_id = $1 AND seq = $2);

-- name: MaxTenantEventSeq :one
-- 当前租户在库中已提交的最大事件位置（空表返回 0），用于续传游标失效或超出当前库序列（如恢复旧备份）时重设内部续传位置。
SELECT coalesce(max(seq), 0)::bigint FROM instance_events WHERE tenant_id = $1;

-- name: PruneInstanceEvents :execrows
-- scope: platform 定期清理过期的实例事件。
-- 删除超过保留期的事件（平台作用域，跨租户的系统维护，不涉及业务数据）。
DELETE FROM instance_events WHERE created_at < $1;

-- name: ListProjectRolesOfUser :many
-- 用户所在的项目与角色：自己的实例要求仍是该项目成员（移出项目后不再可见）。
SELECT project_id, role FROM project_members WHERE tenant_id = $1 AND user_id = $2;

-- name: EmitInstanceEvent :exec
-- 由应用发出的实例事件（instance.warning 等），与触发器使用同一个函数分配续传位置并广播。
SELECT og_emit_event(sqlc.arg('tenant_id')::text, sqlc.arg('project_id')::text, sqlc.arg('instance_id')::text,
                     sqlc.arg('owner_id')::text, sqlc.arg('type')::text, sqlc.arg('data')::jsonb);

-- name: ListInstanceEventsPage :many
-- 一个实例最近的事件（保留期内），最新的在前，按 seq 倒序游标分页；types 为空表示不按类型筛选。
SELECT * FROM instance_events
WHERE tenant_id = sqlc.arg('tenant_id') AND instance_id = sqlc.arg('instance_id')
  AND (sqlc.narg('before_seq')::bigint IS NULL OR seq < sqlc.narg('before_seq')::bigint)
  AND (cardinality(sqlc.arg('types')::text[]) = 0 OR type = ANY (sqlc.arg('types')::text[]))
ORDER BY seq DESC
LIMIT sqlc.arg('page_limit');
