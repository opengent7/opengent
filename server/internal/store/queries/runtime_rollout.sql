-- name: CreateRuntimeRollout :one
INSERT INTO runtime_rollouts (id, runtime_version_id, strategy, canary_percent, failure_threshold_percent, created_by)
VALUES ($1, $2, $3, $4, $5, $6) RETURNING *;

-- name: GetRuntimeRollout :one
SELECT * FROM runtime_rollouts WHERE id = $1;

-- name: LockRuntimeRollout :one
SELECT * FROM runtime_rollouts WHERE id = $1 FOR UPDATE;

-- name: GetOpenRuntimeRollout :one
SELECT * FROM runtime_rollouts WHERE status IN ('active', 'paused');

-- name: ListRuntimeRollouts :many
SELECT * FROM runtime_rollouts WHERE id > sqlc.arg('after_id') ORDER BY id LIMIT sqlc.arg('max_rows');

-- name: ChangeRuntimeRollout :one
UPDATE runtime_rollouts SET status = $2, pause_reason = $3, canary_percent = $4, updated_at = now()
WHERE id = $1 RETURNING *;

-- Platform sweeper / super-admin progress query; tenant-scoped callers can only see their tenant.
-- name: ListRuntimeRolloutCandidates :many
-- scope: platform Runtime 灰度发布任务在平台作用域扫描各租户候选实例。
SELECT * FROM agent_instances
WHERE (tenant_id = $1 OR app_platform_scope())
  AND runtime_version_id <> $2 AND state IN ('running', 'hibernated', 'stopped')
  AND id > sqlc.arg('after_id') ORDER BY id LIMIT sqlc.arg('max_rows');

-- Platform-only discovery followed by tenant-scoped progress updates.
-- name: ListRuntimeRolloutTenants :many
-- scope: platform Runtime 灰度发布任务跨租户发现受影响的租户集合。
SELECT DISTINCT tenant_id FROM runtime_rollout_instances
WHERE (tenant_id = $1 OR app_platform_scope()) AND rollout_id = $2;

-- name: RefreshRuntimeRolloutProgress :exec
UPDATE runtime_rollout_instances r SET status = CASE
    WHEN r.status = 'upgrading' AND o.status = 'failed' THEN 'failed'
    WHEN i.runtime_version_id = sqlc.arg('target') AND
         (r.status = 'pending' OR o.status = 'succeeded') THEN 'applied'
    ELSE r.status END, updated_at = now()
FROM agent_instances i, operations o
WHERE r.tenant_id = $1 AND r.rollout_id = $2 AND r.instance_id = i.id AND i.tenant_id = $1
  AND o.tenant_id = r.tenant_id AND o.id = r.operation_id
  AND r.status = 'upgrading';

-- name: RefreshPendingRuntimeRolloutProgress :exec
-- 等待镜像的实例也可能已经升级（例如成员手动 :upgrade）。
UPDATE runtime_rollout_instances r SET status = 'applied', updated_at = now()
FROM agent_instances i WHERE r.tenant_id = $1 AND r.rollout_id = $2
  AND i.tenant_id = $1 AND i.id = r.instance_id AND i.runtime_version_id = $3 AND r.status IN ('pending', 'waiting_image');

-- name: GetRuntimeRolloutProgress :one
-- scope: platform Runtime 灰度发布任务汇总全平台或单租户进度计数。
SELECT count(*) FILTER (WHERE status = 'pending')::bigint AS pending,
       count(*) FILTER (WHERE status = 'waiting_image')::bigint AS waiting_image,
       count(*) FILTER (WHERE status = 'upgrading')::bigint AS upgrading,
       count(*) FILTER (WHERE status = 'applied')::bigint AS applied,
       count(*) FILTER (WHERE status = 'failed')::bigint AS failed
FROM runtime_rollout_instances WHERE (tenant_id = $1 OR app_platform_scope()) AND rollout_id = $2;

-- name: GetRuntimeRolloutInstance :one
SELECT * FROM runtime_rollout_instances WHERE tenant_id = $1 AND rollout_id = $2 AND instance_id = $3;

-- name: TrackRuntimeRolloutInstance :exec
INSERT INTO runtime_rollout_instances (tenant_id, rollout_id, instance_id) VALUES ($1, $2, $3)
ON CONFLICT (rollout_id, instance_id) DO NOTHING;

-- name: MarkRuntimeRolloutUpgrading :exec
UPDATE runtime_rollout_instances SET status = 'upgrading', operation_id = $4, updated_at = now()
WHERE tenant_id = $1 AND rollout_id = $2 AND instance_id = $3 AND status = 'pending';

-- Platform sweeper discovery; subsequent locks and writes are tenant-scoped.
-- name: ListBlockedRuntimeInstances :many
-- scope: platform Runtime 拉黑处理任务在平台作用域扫描受影响实例。
SELECT i.* FROM agent_instances i JOIN runtime_versions v ON v.id = i.runtime_version_id
WHERE (i.tenant_id = $1 OR app_platform_scope()) AND v.status = 'blocked'
  AND i.state IN ('running', 'hibernated', 'stopped')
  AND i.id > sqlc.arg('after_id') ORDER BY i.id LIMIT sqlc.arg('max_rows');

-- name: RecordBlockedRuntimeNotice :execrows
INSERT INTO runtime_blocked_notices (tenant_id, instance_id, runtime_version_id) VALUES ($1, $2, $3)
ON CONFLICT DO NOTHING;

-- name: SetTenantMaintenanceWindow :exec
UPDATE tenants SET maintenance_window = $2, updated_at = now() WHERE id = $1;

-- name: ListRuntimeRolloutSuperAdmins :many
SELECT id, email, locale FROM users WHERE is_super_admin AND status = 'active';

-- name: TrackWaitingRuntimeRolloutInstance :exec
-- 自定义镜像在目标 Runtime 上还没有可用构建：记为 waiting_image（不设置待生效版本，不计入失败率）。
INSERT INTO runtime_rollout_instances (tenant_id, rollout_id, instance_id, status) VALUES ($1, $2, $3, 'waiting_image')
ON CONFLICT (rollout_id, instance_id) DO NOTHING;

-- name: ResumeWaitingRuntimeRolloutInstance :execrows
-- 构建就绪后继续：waiting_image → pending。
UPDATE runtime_rollout_instances SET status = 'pending', updated_at = now()
WHERE tenant_id = $1 AND rollout_id = $2 AND instance_id = $3 AND status = 'waiting_image';

-- name: GetBlockedRuntimeNoticeTime :one
-- 实例开始等待拉黑版本升级的时间（第一次被清扫任务发现）。
SELECT created_at FROM runtime_blocked_notices WHERE tenant_id = $1 AND instance_id = $2 AND runtime_version_id = $3;
