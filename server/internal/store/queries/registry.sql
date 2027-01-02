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

-- 发布时只串行化镜像更新，允许已锁构建的实例通过镜像外键检查。
-- name: LockCustomImageForPublish :exec
SELECT id FROM custom_images WHERE tenant_id = @tenant_id AND id = @id FOR NO KEY UPDATE;

-- 与回滚初始化一致，先按实例 ID 锁定待更新的实例，再锁构建。
-- name: LockImagePublishInstances :exec
SELECT i.id FROM agent_instances i
WHERE i.tenant_id = @tenant_id AND i.custom_image_id = @custom_image_id
  AND i.pending_image IS NULL AND i.state <> 'purged'
  AND (i.last_runtime_rollout_id = '' OR (i.pending_runtime_version_id IS NULL AND NOT EXISTS (
      SELECT 1 FROM runtime_rollout_instances ri
      JOIN runtime_rollouts r ON r.id = ri.rollout_id
      WHERE ri.tenant_id = i.tenant_id AND ri.instance_id = i.id AND ri.rollout_id = i.last_runtime_rollout_id
        AND ri.applied_mutation_seq = i.runtime_version_mutation_seq
        AND ((ri.status = 'waiting_image' AND r.status IN ('active', 'paused') AND r.rollback_status = '')
             OR (r.rollback_status = 'rolling_back' AND ri.rollback_state IN ('pending', 'waiting_active_op', 'rolling_back')))
  )))
  AND NOT EXISTS (SELECT 1 FROM runtime_verifications v WHERE v.tenant_id = i.tenant_id AND v.instance_id = i.id)
ORDER BY i.id FOR UPDATE OF i;

-- GetPublishableBuild 会对 Runtime 加共享锁。与待生效和回滚一致，先锁 Runtime，再锁构建。
-- name: LockImageRevisionRuntimes :exec
SELECT rv.id FROM runtime_versions rv
WHERE rv.status = 'published' AND EXISTS (
    SELECT 1 FROM custom_image_builds b
    WHERE b.tenant_id = @tenant_id AND b.custom_image_id = @custom_image_id AND b.revision = @revision
      AND b.runtime_version_id = rv.id AND b.status = 'succeeded'
)
ORDER BY rv.id FOR SHARE OF rv;

-- 发布覆盖整个修订，不能只锁审计选中的单一 Runtime 和架构。
-- name: LockImageRevisionBuilds :exec
SELECT b.id FROM custom_image_builds b
WHERE b.tenant_id = @tenant_id AND b.custom_image_id = @custom_image_id AND b.revision = @revision
  AND b.status = 'succeeded'
ORDER BY b.id FOR UPDATE OF b;

-- name: LockRollbackImageBuilds :exec
-- scope: platform 灰度回滚启动时按租户和构建 ID 顺序锁住所有非终态目标，直到回滚状态提交。
SELECT b.id FROM custom_image_builds b
WHERE EXISTS (
    SELECT 1 FROM runtime_rollout_instances ri
    WHERE ri.rollout_id = @rollout_id AND ri.tenant_id = b.tenant_id AND ri.previous_custom_image_build_id = b.id
      AND ri.rollback_state IN ('pending', 'waiting_active_op', 'rolling_back')
)
ORDER BY b.tenant_id, b.id FOR UPDATE OF b;

-- 保留规则与 MarkImageBuildPruned 同步：实例、活跃回滚、已发布修订各 Runtime 各架构最新成功和最新可用构建、每镜像最近 3 次成功构建。
-- name: SweepImageBuildReferences :execrows
-- scope: platform 镜像仓库回收时检查跨租户的构建引用。
WITH retained AS (
    SELECT i.tenant_id, i.custom_image_build_id AS id
    FROM agent_instances i
    WHERE i.custom_image_build_id IS NOT NULL AND i.state <> 'purged'
    UNION
    SELECT i.tenant_id, (i.pending_image ->> 'custom_image_build_id') AS id
    FROM agent_instances i
    WHERE i.pending_image IS NOT NULL AND i.state <> 'purged'
      AND (i.pending_image ->> 'custom_image_build_id') IS NOT NULL
    UNION
    SELECT b.tenant_id, b.id
    FROM (
        SELECT DISTINCT i.tenant_id, i.sandbox_image, i.sandbox_runtime_version_id
        FROM agent_instances i
        WHERE i.sandbox_image IS NOT NULL AND i.state <> 'purged'
    ) s
    JOIN custom_image_builds b
      ON b.tenant_id = s.tenant_id
     AND b.image_ref = s.sandbox_image
     AND b.runtime_version_id = s.sandbox_runtime_version_id
    WHERE b.image_ref <> ''
    UNION
    SELECT b.tenant_id, b.id FROM custom_image_builds b
    JOIN runtime_rollout_instances ri ON ri.tenant_id = b.tenant_id AND ri.previous_custom_image_build_id = b.id
    JOIN runtime_rollouts r ON r.id = ri.rollout_id
    WHERE r.rollback_status = 'rolling_back' AND ri.rollback_state IN ('pending', 'waiting_active_op', 'rolling_back')
    UNION
    SELECT latest.tenant_id, latest.id FROM (
        SELECT DISTINCT ON (b.tenant_id, b.custom_image_id, b.runtime_version_id, b.platform) b.tenant_id, b.id
        FROM custom_image_builds b
        JOIN custom_images ci ON ci.tenant_id = b.tenant_id AND ci.id = b.custom_image_id AND ci.published_revision = b.revision
        JOIN runtime_versions rv ON rv.id = b.runtime_version_id AND rv.status IN ('published', 'deprecated')
        WHERE b.status = 'succeeded'
        ORDER BY b.tenant_id, b.custom_image_id, b.runtime_version_id, b.platform, b.finished_at DESC NULLS LAST, b.id DESC
    ) latest
    UNION
    SELECT usable.tenant_id, usable.id FROM (
        SELECT DISTINCT ON (b.tenant_id, b.custom_image_id, b.runtime_version_id, b.platform) b.tenant_id, b.id
        FROM custom_image_builds b
        JOIN custom_images ci ON ci.tenant_id = b.tenant_id AND ci.id = b.custom_image_id AND ci.published_revision = b.revision
        JOIN usable_custom_image_builds u ON u.tenant_id = b.tenant_id AND u.id = b.id
        WHERE u.runtime_status IN ('published', 'deprecated')
        ORDER BY b.tenant_id, b.custom_image_id, b.runtime_version_id, b.platform, b.finished_at DESC NULLS LAST, b.id DESC
    ) usable
    UNION
    SELECT r.tenant_id, r.id FROM (
        SELECT b.tenant_id, b.id, row_number() OVER (PARTITION BY b.tenant_id, b.custom_image_id ORDER BY b.finished_at DESC NULLS LAST, b.id DESC) AS n
        FROM custom_image_builds b WHERE b.status = 'succeeded'
    ) r WHERE r.n <= 3
), changes AS MATERIALIZED (
    -- 发布、回滚可同时持有多行构建锁。跳过正在写入的行，留到下一轮清扫。
    SELECT b.id, b.unreferenced_since IS NOT NULL AS clear_marker
    FROM custom_image_builds b LEFT JOIN retained r ON r.tenant_id = b.tenant_id AND r.id = b.id
    WHERE (b.unreferenced_since IS NOT NULL AND r.id IS NOT NULL)
       OR (b.unreferenced_since IS NULL AND r.id IS NULL AND b.image_ref <> ''
           AND b.status IN ('succeeded', 'built', 'rejected', 'failed'))
    FOR UPDATE OF b SKIP LOCKED
), cleared AS (
    UPDATE custom_image_builds c SET unreferenced_since = NULL, updated_at = now()
    FROM changes m WHERE c.id = m.id AND m.clear_marker
    RETURNING c.id
)
UPDATE custom_image_builds u SET unreferenced_since = @now::timestamptz, updated_at = now()
FROM changes m WHERE u.id = m.id AND NOT m.clear_marker;

-- name: ListPrunableImageBuilds :many
-- scope: platform 镜像回收任务扫描超过保留宽限期的未引用构建产物。
SELECT b.id, b.tenant_id, b.custom_image_id, b.image_ref, ci.key AS image_key
FROM custom_image_builds b
JOIN custom_images ci ON ci.tenant_id = b.tenant_id AND ci.id = b.custom_image_id
WHERE b.status IN ('succeeded', 'built', 'rejected', 'failed') AND b.image_ref <> '' AND b.unreferenced_since < @cutoff::timestamptz
ORDER BY b.unreferenced_since, b.id
LIMIT @max_rows;

-- pruneBuild 先单独锁定构建，在新的语句快照中复核清扫后可能变化的全部保留条件。
-- name: MarkImageBuildPruned :execrows
UPDATE custom_image_builds b SET status = 'pruned', updated_at = now()
WHERE b.tenant_id = @tenant_id AND b.id = @id AND b.status IN ('succeeded', 'built', 'rejected', 'failed')
  AND b.image_ref <> '' AND b.unreferenced_since < @cutoff::timestamptz
  AND NOT EXISTS (
      SELECT 1 FROM agent_instances i
      WHERE i.tenant_id = b.tenant_id AND i.state <> 'purged'
        AND i.custom_image_build_id IS NOT NULL AND i.custom_image_build_id = b.id
  )
  AND NOT EXISTS (
      SELECT 1 FROM agent_instances i
      WHERE i.tenant_id = b.tenant_id AND i.state <> 'purged'
        AND i.pending_image IS NOT NULL AND (i.pending_image ->> 'custom_image_build_id') = b.id
  )
  AND NOT EXISTS (
      SELECT 1 FROM agent_instances i
      WHERE i.tenant_id = b.tenant_id AND i.state <> 'purged'
        AND i.sandbox_image IS NOT NULL AND i.sandbox_image = b.image_ref
        AND i.sandbox_runtime_version_id = b.runtime_version_id
  )
  AND NOT EXISTS (
      SELECT 1 FROM runtime_rollout_instances ri
      JOIN runtime_rollouts r ON r.id = ri.rollout_id
      WHERE ri.tenant_id = b.tenant_id AND ri.previous_custom_image_build_id = b.id
        AND r.rollback_status = 'rolling_back' AND ri.rollback_state IN ('pending', 'waiting_active_op', 'rolling_back')
  )
  AND b.id NOT IN (
      SELECT latest.id FROM custom_image_builds latest
      JOIN custom_images ci ON ci.tenant_id = latest.tenant_id AND ci.id = latest.custom_image_id AND ci.published_revision = latest.revision
      JOIN runtime_versions rv ON rv.id = latest.runtime_version_id AND rv.status IN ('published', 'deprecated')
      WHERE latest.tenant_id = b.tenant_id AND latest.custom_image_id = b.custom_image_id
        AND latest.runtime_version_id = b.runtime_version_id AND latest.platform = b.platform AND latest.status = 'succeeded'
      ORDER BY latest.finished_at DESC NULLS LAST, latest.id DESC LIMIT 1
  )
  AND b.id NOT IN (
      SELECT usable.id FROM custom_image_builds usable
      JOIN custom_images ci ON ci.tenant_id = usable.tenant_id AND ci.id = usable.custom_image_id AND ci.published_revision = usable.revision
      JOIN usable_custom_image_builds u ON u.tenant_id = usable.tenant_id AND u.id = usable.id
      WHERE usable.tenant_id = b.tenant_id AND usable.custom_image_id = b.custom_image_id
        AND usable.runtime_version_id = b.runtime_version_id AND usable.platform = b.platform AND u.runtime_status IN ('published', 'deprecated')
      ORDER BY usable.finished_at DESC NULLS LAST, usable.id DESC LIMIT 1
  )
  AND b.id NOT IN (
      SELECT recent.id FROM custom_image_builds recent
      WHERE recent.tenant_id = b.tenant_id AND recent.custom_image_id = b.custom_image_id AND recent.status = 'succeeded'
      ORDER BY recent.finished_at DESC NULLS LAST, recent.id DESC LIMIT 3
  );

-- 同一产物仍被其他未回收的构建引用（重新扫描的构建与源构建共用 manifest）时不删除 manifest。
-- name: CountLiveBuildsWithImageRef :one
SELECT count(*) FROM custom_image_builds
WHERE tenant_id = @tenant_id AND image_ref = @image_ref AND image_ref <> '' AND id <> @id AND status <> 'pruned';
