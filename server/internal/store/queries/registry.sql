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

-- 租户镜像存储占用（plan 5.3）：仍有产物的构建（未回收）的新增层按 digest 去重后的压缩大小之和（基础层归平台）。
-- name: TenantImageStorageBytes :one
SELECT coalesce(sum(size), 0)::bigint FROM (
    SELECT DISTINCT ON (l ->> 'digest') (l ->> 'size')::bigint AS size
    FROM custom_image_builds b, jsonb_array_elements(b.layers) l
    WHERE b.tenant_id = $1 AND b.image_ref <> '' AND b.status IN ('built', 'verifying', 'succeeded', 'rejected', 'failed')
      AND NOT coalesce((l ->> 'base')::boolean, false)
    ORDER BY l ->> 'digest'
) layers;

-- 租户已经存放的新增层 digest（构建机在推送前按它去重预估新增占用）。
-- name: TenantImageStoredLayers :many
SELECT DISTINCT (l ->> 'digest')::text AS digest
FROM custom_image_builds b, jsonb_array_elements(b.layers) l
WHERE b.tenant_id = $1 AND b.image_ref <> '' AND b.status IN ('built', 'verifying', 'succeeded', 'rejected', 'failed')
  AND NOT coalesce((l ->> 'base')::boolean, false)
ORDER BY 1
LIMIT 4096;

-- 镜像存储计量（usage_events.kind = image_storage，平台作用域的汇总任务每次采样）：每个镜像一条，instance_id 记镜像 ID；
-- 同一租户内被多个镜像共用的层只计入 ID 最小的镜像，合计与配额口径一致。
-- name: InsertImageStorageSamples :execrows
-- scope: platform 用量汇总任务跨租户采样自定义镜像层存储占用。
INSERT INTO usage_events (tenant_id, project_id, user_id, instance_id, target_id, kind, started_at, value)
SELECT l.tenant_id, coalesce(ci.project_id, ''), '', l.custom_image_id, '', 'image_storage', sqlc.arg('at'), sum(l.size)::float8
FROM (
    SELECT DISTINCT ON (b.tenant_id, l ->> 'digest') b.tenant_id, b.custom_image_id, (l ->> 'size')::bigint AS size
    FROM custom_image_builds b, jsonb_array_elements(b.layers) l
    WHERE b.image_ref <> '' AND b.status IN ('built', 'verifying', 'succeeded', 'rejected', 'failed')
      AND NOT coalesce((l ->> 'base')::boolean, false)
    ORDER BY b.tenant_id, l ->> 'digest', b.custom_image_id
) l
JOIN custom_images ci ON ci.id = l.custom_image_id
GROUP BY l.tenant_id, ci.project_id, l.custom_image_id
HAVING sum(l.size) > 0;

-- 回收：维护仍有产物的构建的 unreferenced_since（plan 5.3 的保留规则）。保留：任一实例当前引用的构建（含验证实例）；
-- 进行中的验证；已发布修订在 published / deprecated Runtime 版本上（按架构）的最新成功构建；每个镜像最近 3 次成功构建。
-- 被拒绝或失败、但已推送产物的构建从不保留（豁免只能在回收前进行）。重新被保留的构建清除标记。
-- 跨租户的平台清扫任务，在平台作用域下执行。
-- name: SweepImageBuildReferences :execrows
-- scope: platform 镜像仓库回收时检查跨租户的构建引用。
WITH retained AS (
    SELECT b.id FROM custom_image_builds b
    WHERE b.image_ref <> '' AND EXISTS (SELECT 1 FROM agent_instances i WHERE i.custom_image_build_id = b.id AND i.state <> 'purged')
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
WHERE u.status IN ('succeeded', 'built', 'rejected', 'failed') AND u.image_ref <> '' AND u.unreferenced_since IS NULL
  AND u.id NOT IN (SELECT id FROM retained);

-- name: ListPrunableImageBuilds :many
-- scope: platform 镜像回收任务扫描超过保留宽限期的未引用构建产物。
SELECT b.id, b.tenant_id, b.custom_image_id, b.image_ref, ci.key AS image_key
FROM custom_image_builds b
JOIN custom_images ci ON ci.id = b.custom_image_id
WHERE b.status IN ('succeeded', 'built', 'rejected', 'failed') AND b.image_ref <> '' AND b.unreferenced_since < @cutoff::timestamptz
ORDER BY b.unreferenced_since, b.id
LIMIT @max_rows;

-- 先标记再删除 manifest：只回收仍未被引用的构建（与清扫之间实例可能刚开始引用它），标记后不会再被实例选中。
-- name: MarkImageBuildPruned :execrows
UPDATE custom_image_builds b SET status = 'pruned', updated_at = now()
WHERE b.tenant_id = @tenant_id AND b.id = @id AND b.status IN ('succeeded', 'built', 'rejected', 'failed')
  AND b.unreferenced_since < @cutoff::timestamptz
  AND NOT EXISTS (SELECT 1 FROM agent_instances i WHERE i.tenant_id = b.tenant_id AND i.custom_image_build_id = b.id AND i.state <> 'purged');

-- 同一产物仍被其他未回收的构建引用（重新扫描的构建与源构建共用 manifest）时不删除 manifest。
-- name: CountLiveBuildsWithImageRef :one
SELECT count(*) FROM custom_image_builds
WHERE tenant_id = @tenant_id AND image_ref = @image_ref AND id <> @id AND status <> 'pruned';
