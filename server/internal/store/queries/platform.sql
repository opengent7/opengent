-- name: GetPlatformSettings :one
SELECT * FROM platform_settings WHERE id = 'default';

-- name: LockPlatformSettings :exec
-- 部分更新平台设置（读取当前值 → 按省略的开关保持原值合并 → 整体写回某一列）前加行锁（第 330 项）：并发的修改串行化，后一个在锁
-- 释放后读到前一个已提交的值（READ COMMITTED 下加锁之后的语句使用新的快照），不会用各自读到的旧值互相覆盖。
SELECT id FROM platform_settings WHERE id = 'default' FOR UPDATE;

-- name: UpdatePlatformSettings :one
UPDATE platform_settings
SET branding = $1, default_locale = $2, default_timezone = $3, verification = coalesce(sqlc.narg(verification)::jsonb, verification), updated_at = now()
WHERE id = 'default'
RETURNING *;

-- name: SetImageBuildServiceOn :execrows
-- 记录本次启动时构建服务是否开启（第 88 项）；只在取值变化时更新，返回 1 的副本负责由关闭变为开启时的补发通知。
UPDATE platform_settings SET image_build_service_on = sqlc.arg('on')::boolean, updated_at = now()
WHERE id = 'default' AND image_build_service_on IS DISTINCT FROM sqlc.arg('on')::boolean;

-- name: SetImageBuildSettings :one
-- 自定义镜像构建的平台设置（限额、扫描下限，plan 4.5 / 6.1），整体替换，由 domain.ParseImageBuildSettings 校验。
UPDATE platform_settings SET image_build = $1, updated_at = now() WHERE id = 'default' RETURNING *;

-- name: SetSecretEnvSettings :one
-- 平台放行的 T3CODE_ 密钥变量名（待确认第 46 项），整体替换，由 domain.SecretEnvSettings 校验。
UPDATE platform_settings SET secret_env = $1, updated_at = now() WHERE id = 'default' RETURNING *;

-- name: UpdatePlan :one
-- 修改套餐；参数为 NULL 的字段保持不变。max_projects 为 0 表示不限（存为 NULL）。配额拆成 default_quotas 与 image_quotas 两列
-- （domain.Quotas.PlanColumns），两者同时写入。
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
-- 跨租户项目列表（平台作用域）；tenant_id / q 为空表示不过滤；q 已转义 LIKE 通配符。
SELECT p.id, p.tenant_id, p.slug, p.name, p.status, p.created_at,
       t.slug AS tenant_slug, t.name AS tenant_name,
       (SELECT count(*) FROM project_members pm WHERE pm.tenant_id = p.tenant_id AND pm.project_id = p.id AND NOT starts_with(pm.user_id, 'sa_'))::bigint AS member_count,
       (SELECT count(*) FROM agent_instances i WHERE i.tenant_id = p.tenant_id AND i.project_id = p.id AND i.state <> 'purged')::bigint AS instance_count
FROM projects p
JOIN tenants t ON t.id = p.tenant_id
WHERE (sqlc.narg('tenant_id')::text IS NULL OR p.tenant_id = sqlc.narg('tenant_id'))
  AND (sqlc.narg('q')::text IS NULL OR p.name ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\'
       OR p.slug ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\')
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (p.created_at, p.id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY p.created_at, p.id
LIMIT sqlc.arg('page_limit');

-- name: ListPlatformUsers :many
-- scope: platform 超级管理员跨租户列出平台用户及其所属租户。
-- 跨租户用户列表（平台作用域），附带所属租户；q 已转义 LIKE 通配符。
SELECT u.id, u.email, u.name, u.status, u.is_super_admin, u.last_login_at, u.created_at,
       coalesce((SELECT jsonb_agg(jsonb_build_object('id', t.id, 'slug', t.slug, 'role', m.role) ORDER BY t.slug)
                 FROM memberships m JOIN tenants t ON t.id = m.tenant_id
                 WHERE m.user_id = u.id), '[]'::jsonb)::jsonb AS tenants
FROM users u
WHERE u.kind = 'human'
  AND (sqlc.narg('q')::text IS NULL OR u.email ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\'
       OR u.name ILIKE '%' || sqlc.narg('q') || '%' ESCAPE '\')
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (u.created_at, u.id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY u.created_at, u.id
LIMIT sqlc.arg('page_limit');

-- name: SetInstanceLogSettings :one
-- 实例日志返回前是否替换格式已知的 Key 与令牌（第 228 项），整体替换，由 domain.InstanceLogSettings 校验。
UPDATE platform_settings SET instance_logs = $1, updated_at = now() WHERE id = 'default' RETURNING *;
