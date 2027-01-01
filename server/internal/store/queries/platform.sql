-- name: GetPlatformSettings :one
SELECT * FROM platform_settings WHERE id = 'default';

-- name: LockPlatformSettings :exec
-- 部分更新平台设置前加行锁：串行化并发修改，确保 READ COMMITTED 下后到者读到已提交的新值。
SELECT id FROM platform_settings WHERE id = 'default' FOR UPDATE;

-- name: UpdatePlatformSettings :one
UPDATE platform_settings
SET branding = $1, default_locale = $2, default_timezone = $3, verification = coalesce(sqlc.narg(verification)::jsonb, verification), updated_at = now()
WHERE id = 'default'
RETURNING *;

-- name: SetImageBuildServiceOn :execrows
-- 仅在状态变更时更新，返回 1 的副本负责由关变开时的补发通知。
UPDATE platform_settings SET image_build_service_on = sqlc.arg('on')::boolean, updated_at = now()
WHERE id = 'default' AND image_build_service_on IS DISTINCT FROM sqlc.arg('on')::boolean;

-- name: SetImageBuildSettings :one
UPDATE platform_settings SET image_build = $1, updated_at = now() WHERE id = 'default' RETURNING *;

-- name: SetSecretEnvSettings :one
UPDATE platform_settings SET secret_env = $1, updated_at = now() WHERE id = 'default' RETURNING *;

-- name: UpdatePlan :one
UPDATE plans
SET name = coalesce(sqlc.narg('name'), name),
    default_quotas = coalesce(sqlc.narg('default_quotas'), default_quotas),
    image_quotas = coalesce(sqlc.narg('image_quotas'), image_quotas),
    max_projects = CASE WHEN sqlc.narg('max_projects')::integer IS NULL THEN max_projects
                        WHEN sqlc.narg('max_projects')::integer = 0 THEN NULL
                        ELSE sqlc.narg('max_projects')::integer END,
    allow_saas_sandbox = coalesce(sqlc.narg('allow_saas_sandbox'), allow_saas_sandbox),
    self_service = coalesce(sqlc.narg('self_service'), self_service),
    allow_relay = coalesce(sqlc.narg('allow_relay'), allow_relay),
    updated_at = now()
WHERE id = sqlc.arg('id')
RETURNING *;

-- name: ListPlatformProjects :many
-- scope: platform 超级管理员分页查看跨租户项目列表。
SELECT p.id, p.tenant_id, p.slug, p.name, p.status, p.created_at,
       t.slug AS tenant_slug, t.name AS tenant_name,
       (SELECT count(*) FROM project_members pm WHERE pm.tenant_id = p.tenant_id AND pm.project_id = p.id AND NOT starts_with(pm.user_id, 'sa_'))::bigint AS member_count,
       (SELECT count(*) FROM agent_instances i WHERE i.tenant_id = p.tenant_id AND i.project_id = p.id AND i.state <> 'purged')::bigint AS instance_count
FROM projects p
JOIN tenants t ON t.id = p.tenant_id
WHERE (sqlc.narg('tenant_id')::text IS NULL OR p.tenant_id = sqlc.narg('tenant_id'))
  AND (sqlc.narg('status')::text IS NULL OR p.status = sqlc.narg('status'))
  AND (sqlc.narg('q')::text IS NULL OR p.name ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\'
       OR p.slug ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\')
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (p.created_at, p.id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY p.created_at, p.id
LIMIT sqlc.arg('page_limit');

-- name: ListPlatformUsers :many
-- scope: platform 超级管理员跨租户列出平台用户及其所属租户。
SELECT u.id, u.email, u.name, u.status, u.is_super_admin, u.last_login_at, u.created_at,
       coalesce((SELECT jsonb_agg(jsonb_build_object('id', t.id, 'slug', t.slug, 'role', m.role) ORDER BY t.slug)
                 FROM memberships m JOIN tenants t ON t.id = m.tenant_id
                 WHERE m.user_id = u.id), '[]'::jsonb)::jsonb AS tenants
FROM users u
WHERE u.kind = 'human'
  AND (sqlc.narg('status')::text IS NULL OR u.status = sqlc.narg('status'))
  AND (sqlc.narg('is_super_admin')::boolean IS NULL OR u.is_super_admin = sqlc.narg('is_super_admin'))
  AND (sqlc.narg('q')::text IS NULL OR u.email ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\'
       OR u.name ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\')
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (u.created_at, u.id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY u.created_at, u.id
LIMIT sqlc.arg('page_limit');

-- name: SetInstanceLogSettings :one
UPDATE platform_settings SET instance_logs = $1, updated_at = now() WHERE id = 'default' RETURNING *;

-- name: SetRuntimeVerificationSettings :one
UPDATE platform_settings SET verification = $1, updated_at = now() WHERE id = 'default' RETURNING *;

-- name: GetRuntimeRegistrationSettings :one
SELECT runtime_registration FROM platform_settings WHERE id = 'default';

-- name: LockRuntimeRegistrationSettings :one
SELECT runtime_registration FROM platform_settings WHERE id = 'default' FOR UPDATE;

-- name: UpdateRuntimeRegistrationSettings :one
UPDATE platform_settings SET runtime_registration = $1, updated_at = now() WHERE id = 'default' RETURNING runtime_registration;

-- name: GetPlatformProviderPolicy :one
-- scope: platform 读取平台级 D-129 个人订阅登录总闸门设置。
SELECT provider_policy FROM platform_settings WHERE id = 'default';

-- name: LockPlatformProviderPolicy :one
-- scope: platform 串行化平台级 D-129 个人订阅登录策略修改。
SELECT provider_policy FROM platform_settings WHERE id = 'default' FOR UPDATE;

-- name: UpdatePlatformProviderPolicy :one
-- scope: platform 更新平台级 D-129 个人订阅登录总闸门设置。
UPDATE platform_settings SET provider_policy = $1, updated_at = now() WHERE id = 'default' RETURNING provider_policy;

-- name: GetPlatformT3Policy :one
-- scope: platform 读取平台级 T3 ManagedPolicy 与 ServerSettings 基线治理配置。
SELECT t3_policy FROM platform_settings WHERE id = 'default';

-- name: LockPlatformT3Policy :one
-- scope: platform 串行化平台级 T3 策略基线修改。
SELECT t3_policy FROM platform_settings WHERE id = 'default' FOR UPDATE;

-- name: UpdatePlatformT3Policy :one
-- scope: platform 更新平台级 T3 策略基线配置。
UPDATE platform_settings SET t3_policy = $1, updated_at = now() WHERE id = 'default' RETURNING t3_policy;

-- name: LockPlatformDefaultRuntimeRevision :one
-- scope: platform 串行化默认 Runtime 晋升与灰度回滚互斥检查。
SELECT default_runtime_revision FROM platform_settings WHERE id = 'default' FOR UPDATE;

-- name: ListActiveTenantIDs :many
-- scope: platform 平台策略收紧时列出所有活跃非系统租户以便立即触发运行中实例同步。
SELECT id FROM tenants WHERE NOT system AND status = 'active' ORDER BY id;

-- name: PlatformOverviewCounts :one
-- scope: platform 平台概览基础计数：租户（不含系统租户）、待审批注册申请、项目与人类用户。
WITH non_system_tenants AS MATERIALIZED (
    SELECT id, status FROM tenants WHERE NOT system
)
SELECT
    tc.tenants_total,
    tc.tenants_active,
    tc.tenants_suspended,
    tc.tenants_deleting,
    sr.signup_requests_pending,
    pc.projects_total,
    pc.projects_active,
    uc.users_total,
    uc.users_active
FROM (
    SELECT
        count(*)::bigint AS tenants_total,
        count(*) FILTER (WHERE status = 'active')::bigint AS tenants_active,
        count(*) FILTER (WHERE status = 'suspended')::bigint AS tenants_suspended,
        count(*) FILTER (WHERE status = 'deleting')::bigint AS tenants_deleting
    FROM non_system_tenants
) tc
CROSS JOIN (
    SELECT count(*)::bigint AS signup_requests_pending
    FROM signup_requests
    WHERE status = 'pending_approval'
) sr
CROSS JOIN (
    SELECT
        count(*)::bigint AS projects_total,
        count(*) FILTER (WHERE p.status = 'active')::bigint AS projects_active
    FROM projects p
    JOIN non_system_tenants t ON t.id = p.tenant_id
) pc
CROSS JOIN (
    SELECT
        count(*)::bigint AS users_total,
        count(*) FILTER (WHERE status = 'active')::bigint AS users_active
    FROM users
    WHERE kind = 'human'
) uc;

-- name: PlatformCountInstancesByState :many
-- scope: platform 平台概览：跨租户（不含系统租户）按状态统计实例数与资源占用，不含已清除实例。
WITH non_system_tenants AS MATERIALIZED (
    SELECT id FROM tenants WHERE NOT system
)
SELECT i.state,
       count(*)::int AS count,
       coalesce(sum(i.cpu_millis), 0)::bigint AS cpu_millis,
       coalesce(sum(i.memory_bytes), 0)::bigint AS memory_bytes
FROM agent_instances i
JOIN non_system_tenants t ON t.id = i.tenant_id
WHERE i.state <> 'purged'
GROUP BY i.state
ORDER BY i.state;

-- name: ListPlatformTargetHealthRows :many
-- scope: platform 平台概览：跨租户与资源池的执行目标状态输入（配合 domain 层计算就绪状态）。
SELECT et.id, et.tenant_id, et.type, et.access_mode,
       coalesce(kc.healthy, false)::boolean AS k8s_healthy,
       (sc.target_id IS NOT NULL)::boolean AS has_sandbox_cfg,
       coalesce(sc.key_last4, '')::text AS sandbox_key_last4,
       coalesce(sc.healthy, false)::boolean AS sandbox_healthy,
       coalesce(sc.driver, '')::text AS sandbox_driver
FROM execution_targets et
LEFT JOIN target_k8s_credentials kc ON kc.tenant_id = et.tenant_id AND kc.target_id = et.id
LEFT JOIN target_sandbox_configs sc ON sc.tenant_id = et.tenant_id AND sc.target_id = et.id;

-- name: ListPlatformNodeHealthRows :many
-- scope: platform 平台概览：跨租户与资源池的节点心跳与封锁状态。
SELECT id, tenant_id, target_id, cordoned, last_heartbeat_at
FROM target_nodes;

-- name: PlatformImageBuildSummary :one
-- scope: platform 平台概览统计进行中与近 24 小时失败的自定义镜像构建数。
SELECT
    (SELECT count(*) FROM custom_image_builds
     WHERE status IN ('queued', 'preparing', 'building', 'scanning', 'publishing', 'verifying'))::bigint AS active,
    (SELECT count(*) FROM custom_image_builds
     WHERE status IN ('failed', 'rejected') AND finished_at >= sqlc.arg('failed_since')::timestamptz)::bigint AS failed_24h;

-- name: PlatformDailyUsage :many
-- scope: platform 平台概览：跨租户（不含系统租户）按时区汇总每日用量。
WITH non_system_tenants AS MATERIALIZED (
    SELECT id FROM tenants WHERE NOT system
)
SELECT (r.period_start AT TIME ZONE sqlc.arg('tz')::text)::date AS day, r.metric, sum(r.value)::float8 AS total
FROM usage_records r
JOIN non_system_tenants t ON t.id = r.tenant_id
WHERE r.period_start >= sqlc.arg('since')
GROUP BY 1, 2
ORDER BY 1, 2;

-- name: PlatformDailyWakeDuration :many
-- scope: platform 平台概览：跨租户（不含系统租户）按时区汇总每日唤醒耗时与非取消失败数。
WITH non_system_tenants AS MATERIALIZED (
    SELECT id FROM tenants WHERE NOT system
)
SELECT (o.finished_at AT TIME ZONE sqlc.arg('tz')::text)::date AS day,
       coalesce(sum(greatest(0, extract(epoch FROM (o.finished_at - o.created_at))) * 1000) FILTER (WHERE o.status = 'succeeded'), 0)::float8 AS duration_ms,
       count(*) FILTER (WHERE o.status = 'succeeded')::bigint AS sample_count,
       count(*) FILTER (WHERE o.status = 'failed' AND o.error_code <> 'CANCELLED')::bigint AS failed_count
FROM operations o
JOIN non_system_tenants t ON t.id = o.tenant_id
WHERE o.type = 'wake' AND o.status IN ('succeeded', 'failed')
  AND o.finished_at >= sqlc.arg('since')::timestamptz
GROUP BY day ORDER BY day;

-- name: PlatformTopTenants :many
-- scope: platform 平台概览：按运行中实例数、实例总数与创建时间排序的前 N 个租户及其资源占用。
WITH top AS (
    SELECT t.id, t.slug, t.name, t.status, t.created_at,
           coalesce(ins.instances_total, 0)::bigint AS instances_total,
           coalesce(ins.running_instances, 0)::bigint AS running_instances,
           coalesce(ins.running_cpu_millis, 0)::bigint AS running_cpu_millis,
           coalesce(ins.running_memory_bytes, 0)::bigint AS running_memory_bytes
    FROM tenants t
    LEFT JOIN (
        SELECT tenant_id,
               count(*)::bigint AS instances_total,
               count(*) FILTER (WHERE state = ANY(sqlc.arg('running_states')::text[]))::bigint AS running_instances,
               coalesce(sum(cpu_millis) FILTER (WHERE state = ANY(sqlc.arg('running_states')::text[])), 0)::bigint AS running_cpu_millis,
               coalesce(sum(memory_bytes) FILTER (WHERE state = ANY(sqlc.arg('running_states')::text[])), 0)::bigint AS running_memory_bytes
        FROM agent_instances
        WHERE state <> 'purged'
        GROUP BY tenant_id
    ) ins ON ins.tenant_id = t.id
    WHERE NOT t.system
    ORDER BY running_instances DESC, instances_total DESC, t.created_at DESC, t.id DESC
    LIMIT sqlc.arg('limit_count')
)
SELECT top.id, top.slug, top.name, top.status, top.created_at,
       (SELECT count(*) FROM projects p WHERE p.tenant_id = top.id)::bigint AS projects_count,
       top.instances_total,
       top.running_instances,
       top.running_cpu_millis,
       top.running_memory_bytes
FROM top
ORDER BY top.running_instances DESC, top.instances_total DESC, top.created_at DESC, top.id DESC;

-- name: GetPlatformT3PolicyForShare :one
-- scope: platform 租户编辑策略时先固定平台上限，再锁租户。
SELECT t3_policy FROM platform_settings WHERE id = 'default' FOR SHARE;

-- name: ListPolicyTenantIDs :many
-- scope: platform 暂停后恢复的租户也需要重新确认受管策略。
SELECT id FROM tenants WHERE NOT system AND status IN ('active', 'suspended') ORDER BY id;
