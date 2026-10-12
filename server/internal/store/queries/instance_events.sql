-- name: ListInstanceEventsAfter :many
-- 续传：租户内 seq 之后的事件（可见范围由调用方按项目与所有者过滤）。
SELECT * FROM instance_events WHERE tenant_id = $1 AND seq > $2 ORDER BY seq LIMIT $3;

-- name: InstanceEventExists :one
-- 续传位置是否仍在保留期内。
SELECT EXISTS (SELECT 1 FROM instance_events WHERE tenant_id = $1 AND seq = $2);

-- name: PruneInstanceEvents :execrows
-- 删除超过保留期的事件（平台作用域，跨租户的系统维护，不涉及业务数据）。
DELETE FROM instance_events WHERE created_at < $1;

-- name: ListProjectsAdministeredBy :many
-- 用户担任项目管理员的项目（事件流 scope=tenant 的可见范围）。
SELECT project_id FROM project_members WHERE tenant_id = $1 AND user_id = $2 AND role = 'project_admin';
