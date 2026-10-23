-- 平台镜像仓库：机器人凭据、实例目标类型、镜像存储用量与构建产物回收（自定义镜像 CI2）。

-- 串行化同一（租户、目标）的机器人凭据签发与轮换。
-- name: LockRegistryRobots :exec
SELECT pg_advisory_xact_lock(hashtextextended('opengent.registry_robot:' || @tenant_id::text || ':' || @target_id::text, 0));

-- 当前使用的凭据：最晚过期、未吊销的一个（轮换后旧凭据保留到过期）。
-- name: GetActiveRegistryRobot :one
SELECT * FROM registry_robot_credentials
WHERE tenant_id = $1 AND target_id = $2 AND revoked_at IS NULL
ORDER BY expires_at DESC, id DESC
LIMIT 1;

-- name: GetRegistryRobot :one
SELECT * FROM registry_robot_credentials WHERE tenant_id = $1 AND id = $2;

-- name: CreateRegistryRobot :one
INSERT INTO registry_robot_credentials (id, tenant_id, target_id, username, secret_hash, secret_enc, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: RevokeTenantRegistryRobots :execrows
UPDATE registry_robot_credentials SET revoked_at = now(), updated_at = now()
WHERE tenant_id = $1 AND revoked_at IS NULL;

-- 实例所在目标的类型：本租户目标或平台资源池目标（资源池目标对被分配的租户只读可见）。
-- name: GetRegistryTargetType :one
SELECT type FROM execution_targets
WHERE id = @id AND (tenant_id = @tenant_id OR tenant_id = @pool_tenant_id);

-- 租户镜像存储占用：未回收的成功构建的新增层大小之和。
-- TODO(CI4): 按层 digest 去重（同一镜像的多次构建可能共享新增层），需要 publish 写入 layers 后实现。
-- name: TenantImageStorageBytes :one
SELECT COALESCE(sum(added_bytes), 0)::bigint FROM custom_image_builds
WHERE tenant_id = $1 AND status = 'succeeded';

-- 回收：维护成功构建的 unreferenced_since（plan 5.3 的保留规则）。保留：任一实例当前引用的构建；已发布修订在
-- published / deprecated Runtime 版本上（按架构）的最新成功构建；每个镜像最近 3 次成功构建。重新被保留的构建清除标记。
-- 跨租户的平台清扫任务，在平台作用域下执行。
-- name: SweepImageBuildReferences :execrows
WITH retained AS (
    SELECT b.id FROM custom_image_builds b
    WHERE b.status = 'succeeded' AND EXISTS (SELECT 1 FROM agent_instances i WHERE i.custom_image_build_id = b.id)
    UNION
    SELECT latest.id FROM (
        SELECT DISTINCT ON (b.custom_image_id, b.runtime_version_id, b.platform) b.id
        FROM custom_image_builds b
        JOIN custom_images ci ON ci.id = b.custom_image_id AND ci.published_revision = b.revision
        JOIN runtime_versions rv ON rv.id = b.runtime_version_id AND rv.status IN ('published', 'deprecated')
        WHERE b.status = 'succeeded'
        ORDER BY b.custom_image_id, b.runtime_version_id, b.platform, b.finished_at DESC NULLS LAST, b.id DESC
    ) latest
    UNION
    SELECT r.id FROM (
        SELECT b.id, row_number() OVER (PARTITION BY b.custom_image_id ORDER BY b.finished_at DESC NULLS LAST, b.id DESC) AS n
        FROM custom_image_builds b WHERE b.status = 'succeeded'
    ) r WHERE r.n <= 3
), cleared AS (
    UPDATE custom_image_builds c SET unreferenced_since = NULL, updated_at = now()
    WHERE c.unreferenced_since IS NOT NULL AND c.id IN (SELECT id FROM retained)
    RETURNING c.id
)
UPDATE custom_image_builds u SET unreferenced_since = @now::timestamptz, updated_at = now()
WHERE u.status = 'succeeded' AND u.unreferenced_since IS NULL AND u.id NOT IN (SELECT id FROM retained);

-- name: ListPrunableImageBuilds :many
SELECT b.id, b.tenant_id, b.custom_image_id, b.image_ref, ci.key AS image_key
FROM custom_image_builds b
JOIN custom_images ci ON ci.id = b.custom_image_id
WHERE b.status = 'succeeded' AND b.unreferenced_since < @cutoff::timestamptz
ORDER BY b.unreferenced_since, b.id
LIMIT @max_rows;

-- 先标记再删除 manifest：只回收仍未被引用的构建（与清扫之间实例可能刚开始引用它），标记后不会再被实例选中。
-- name: MarkImageBuildPruned :execrows
UPDATE custom_image_builds b SET status = 'pruned', updated_at = now()
WHERE b.tenant_id = @tenant_id AND b.id = @id AND b.status = 'succeeded' AND b.unreferenced_since < @cutoff::timestamptz
  AND NOT EXISTS (SELECT 1 FROM agent_instances i WHERE i.custom_image_build_id = b.id);
