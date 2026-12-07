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

-- name: GetRegistryTargetType :one
SELECT type FROM execution_targets
WHERE id = @id AND (tenant_id = @tenant_id OR tenant_id = @pool_tenant_id);

-- name: TenantImageStorageBytes :one
SELECT coalesce(sum(size), 0)::bigint FROM (
    SELECT DISTINCT ON (l ->> 'digest') (l ->> 'size')::bigint AS size
    FROM custom_image_builds b, jsonb_array_elements(b.layers) l
    WHERE b.tenant_id = $1 AND b.image_ref <> '' AND b.status IN ('built', 'verifying', 'succeeded', 'rejected', 'failed')
      AND NOT coalesce((l ->> 'base')::boolean, false)
    ORDER BY l ->> 'digest'
) layers;

-- name: TenantImageStoredLayers :many
SELECT DISTINCT (l ->> 'digest')::text AS digest
FROM custom_image_builds b, jsonb_array_elements(b.layers) l
WHERE b.tenant_id = $1 AND b.image_ref <> '' AND b.status IN ('built', 'verifying', 'succeeded', 'rejected', 'failed')
  AND NOT coalesce((l ->> 'base')::boolean, false)
ORDER BY 1
LIMIT 4096;

-- 同租户内多镜像共用的层按 ORDER BY 仅计入 custom_image_id 最小的镜像，使合计与配额口径一致。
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

-- 保留规则：活跃实例引用、已发布修订各架构最新成功构建及每镜像最近 3 次成功构建；重新被保留的清除标记。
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
