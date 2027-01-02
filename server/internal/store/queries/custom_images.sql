-- name: CreateCustomImage :one
INSERT INTO custom_images (id, tenant_id, project_id, key, name, description, auto_rebuild, allowed_project_ids, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, sqlc.arg('allowed_project_ids')::text[], $8)
RETURNING *;

-- name: GetCustomImage :one
SELECT * FROM custom_images WHERE tenant_id = $1 AND id = $2;

-- name: GetCustomImageForUpdate :one
SELECT * FROM custom_images WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: ListCustomImages :many
SELECT * FROM custom_images WHERE tenant_id = $1 ORDER BY project_id NULLS FIRST, key;

-- name: CountCustomImages :one
SELECT count(*) FROM custom_images WHERE tenant_id = $1;

-- name: CountProjectCustomImages :one
SELECT count(*) FROM custom_images WHERE tenant_id = sqlc.arg('tenant_id') AND project_id = sqlc.arg('project_id')::text;

-- name: UpdateCustomImage :one
UPDATE custom_images
SET name = coalesce(sqlc.narg('name'), name),
    description = coalesce(sqlc.narg('description'), description),
    auto_rebuild = coalesce(sqlc.narg('auto_rebuild'), auto_rebuild),
    allowed_project_ids = coalesce(sqlc.narg('allowed_project_ids')::text[], allowed_project_ids),
    verification = coalesce(sqlc.narg('verification'), verification),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: DeleteCustomImage :execrows
DELETE FROM custom_images WHERE tenant_id = $1 AND id = $2;

-- name: CountCustomImageInstances :one
SELECT count(*) FROM agent_instances i
WHERE i.tenant_id = sqlc.arg('tenant_id')
  AND i.state <> 'purged'
  AND (i.custom_image_id = sqlc.arg('custom_image_id')::text
       OR i.pending_image ->> 'custom_image_id' = sqlc.arg('custom_image_id')::text
       OR EXISTS (
           SELECT 1 FROM custom_image_builds b
           WHERE b.tenant_id = i.tenant_id AND b.custom_image_id = sqlc.arg('custom_image_id')::text
             AND b.image_ref = i.sandbox_image AND b.image_ref <> '' AND b.runtime_version_id = i.sandbox_runtime_version_id
       )
       OR i.custom_image_build_id IN (
           SELECT b.id FROM custom_image_builds b
           WHERE b.tenant_id = sqlc.arg('tenant_id') AND b.custom_image_id = sqlc.arg('custom_image_id')::text
       ));

-- name: ClearPurgedCustomImageRefs :exec
-- 清理已彻底清除（purged）实例对即将删除自定义镜像及其构建的外键引用，避免阻断镜像删除；活跃实例的外键保护保持不变。
UPDATE agent_instances i
SET custom_image_id = CASE
        WHEN i.custom_image_id = sqlc.arg('custom_image_id')::text THEN NULL
        ELSE i.custom_image_id
    END,
    custom_image_build_id = CASE
        WHEN i.custom_image_id = sqlc.arg('custom_image_id')::text
             OR i.custom_image_build_id IN (
                 SELECT b.id FROM custom_image_builds b
                 WHERE b.tenant_id = sqlc.arg('tenant_id') AND b.custom_image_id = sqlc.arg('custom_image_id')::text
             )
        THEN NULL
        ELSE i.custom_image_build_id
    END,
    pending_image = CASE
        WHEN i.pending_image ->> 'custom_image_id' = sqlc.arg('custom_image_id')::text THEN NULL
        ELSE i.pending_image
    END
WHERE i.tenant_id = sqlc.arg('tenant_id')
  AND i.state = 'purged'
  AND (i.custom_image_id = sqlc.arg('custom_image_id')::text
       OR i.custom_image_build_id IN (
           SELECT b.id FROM custom_image_builds b
           WHERE b.tenant_id = sqlc.arg('tenant_id') AND b.custom_image_id = sqlc.arg('custom_image_id')::text
       )
       OR i.pending_image ->> 'custom_image_id' = sqlc.arg('custom_image_id')::text);

-- name: FindFallbackVerificationOwner :one
-- 项目镜像未显式指定验证所有者且构建发起人不能作为实例所有者（如平台超管或服务账号）时，挑选该项目中具备建实例权限的活跃人类成员。
SELECT m.user_id
FROM memberships m
JOIN users u ON u.id = m.user_id
LEFT JOIN project_members pm
  ON pm.tenant_id = m.tenant_id AND pm.project_id = sqlc.arg('project_id') AND pm.user_id = m.user_id
WHERE m.tenant_id = sqlc.arg('tenant_id')
  AND m.status = 'active'
  AND u.status = 'active'
  AND u.kind = 'human'
  AND NOT starts_with(m.user_id, 'sa_')
  AND (pm.role IN ('project_admin', 'member') OR m.role = 'tenant_admin')
ORDER BY
  CASE WHEN pm.role = 'project_admin' THEN 0 WHEN pm.role = 'member' THEN 1 ELSE 2 END,
  m.created_at,
  m.user_id
LIMIT 1;

-- name: CountTenantProjects :one
SELECT count(*) FROM projects WHERE tenant_id = $1 AND id = ANY(sqlc.arg('project_ids')::text[]);

-- name: NextCustomImageRevision :one
SELECT coalesce(max(revision), 0)::integer + 1 FROM custom_image_revisions WHERE tenant_id = $1 AND custom_image_id = $2;

-- name: CreateCustomImageRevision :one
INSERT INTO custom_image_revisions (
    tenant_id, project_id, custom_image_id, revision, spec, spec_hash, dockerfile, approval_status, reviewed_by, reviewed_at, created_by
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING *;

-- name: GetCustomImageRevision :one
SELECT * FROM custom_image_revisions WHERE tenant_id = $1 AND custom_image_id = $2 AND revision = $3;

-- name: GetCustomImageRevisionForUpdate :one
SELECT * FROM custom_image_revisions WHERE tenant_id = $1 AND custom_image_id = $2 AND revision = $3 FOR UPDATE;

-- name: GetLatestCustomImageRevision :one
SELECT * FROM custom_image_revisions WHERE tenant_id = $1 AND custom_image_id = $2 ORDER BY revision DESC LIMIT 1;

-- name: ListCustomImageRevisions :many
SELECT * FROM custom_image_revisions WHERE tenant_id = $1 AND custom_image_id = $2 ORDER BY revision DESC;

-- name: CustomImageRevisionSummaries :many
SELECT custom_image_id,
       max(revision)::integer AS latest_revision,
       count(*) FILTER (WHERE approval_status = 'pending')::integer AS pending_revisions
FROM custom_image_revisions WHERE tenant_id = $1 GROUP BY custom_image_id;

-- name: GetCustomImageRevisionSummary :one
SELECT coalesce(max(revision), 0)::integer AS latest_revision,
       count(*) FILTER (WHERE approval_status = 'pending')::integer AS pending_revisions
FROM custom_image_revisions
WHERE tenant_id = sqlc.arg('tenant_id') AND custom_image_id = sqlc.arg('custom_image_id');

-- name: ReviewCustomImageRevision :one
-- 审批只作用于待审批的修订；并发审批时后到者得到 no rows。
UPDATE custom_image_revisions
SET approval_status = sqlc.arg('approval_status'), reviewed_by = sqlc.arg('reviewed_by'), reviewed_at = now(),
    reject_reason = sqlc.arg('reject_reason'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND custom_image_id = sqlc.arg('custom_image_id') AND revision = sqlc.arg('revision')
  AND approval_status = 'pending'
RETURNING *;

-- name: CreateCustomImageBuild :one
INSERT INTO custom_image_builds (
    id, tenant_id, project_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, created_by,
    source_build_id, image_ref, image_repository
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
RETURNING *;

-- name: GetCustomImageBuildForUpdate :one
SELECT * FROM custom_image_builds WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: GetCustomImageBuild :one
SELECT * FROM custom_image_builds WHERE tenant_id = $1 AND id = $2;

-- name: ListCustomImageBuildsPage :many
SELECT id, project_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger,
       status, error_code, error, image_ref, image_tag, added_bytes,
       scan_status, scan_summary, scan_db_version, scan_waiver, scanned_at,
       verification_status, verification_id, source_build_id, stripped_files,
       log_bytes, log_truncated, build_seconds, started_at, finished_at,
       created_by, created_at, updated_at
FROM custom_image_builds
WHERE tenant_id = sqlc.arg('tenant_id') AND custom_image_id = sqlc.arg('custom_image_id')
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('page_limit');

-- name: GetPublishedRuntimeVersion :one
SELECT * FROM runtime_versions WHERE (id = $1 OR version = $1) AND status = 'published';

-- name: ListQueuedImageBuilds :many
-- scope: platform 构建调度扫描排队中的构建（跨租户的构建队列）。
-- 按创建顺序游标读取，跳过已达并发上限的租户与无空闲构建槽位的架构，避免队头阻塞。
SELECT * FROM custom_image_builds
WHERE status = 'queued'
  AND platform = ANY(sqlc.arg('platforms')::text[])
  AND NOT (tenant_id = ANY(sqlc.arg('excluded_tenants')::text[]))
  AND (sqlc.narg('after_created_at')::timestamptz IS NULL
       OR (created_at, id) > (sqlc.narg('after_created_at')::timestamptz, sqlc.narg('after_id')::text))
ORDER BY created_at, id
LIMIT sqlc.arg('max_rows');

-- name: CountActiveImageBuildsByTenant :many
-- scope: platform 构建派发任务跨租户统计各租户进行中的构建数。
SELECT tenant_id, count(*)::integer AS active FROM custom_image_builds
WHERE status IN ('preparing', 'building', 'scanning', 'publishing') GROUP BY tenant_id;

-- name: ListImageBuilderNodes :many
-- scope: platform 构建派发任务跨租户扫描在线的构建机节点与集群。
SELECT n.id, n.tenant_id, n.target_id, n.arch, n.cluster, n.sandbox_runtimes, n.capacity, n.created_at, t.type AS target_type, t.role, t.build_enabled,
       (SELECT count(*) FROM custom_image_builds b
        WHERE b.builder_node_id = n.id AND b.status IN ('preparing', 'building', 'scanning', 'publishing'))::integer AS active_builds,
       (SELECT count(*) FROM custom_image_builds b
        WHERE b.builder_node_id = n.id AND b.platform = 'linux/amd64'
          AND b.status IN ('preparing', 'building', 'scanning', 'publishing'))::integer AS active_amd64_builds,
       (SELECT count(*) FROM custom_image_builds b
        WHERE b.builder_node_id = n.id AND b.platform = 'linux/arm64'
          AND b.status IN ('preparing', 'building', 'scanning', 'publishing'))::integer AS active_arm64_builds
FROM target_nodes n
JOIN execution_targets t ON t.tenant_id = n.tenant_id AND t.id = n.target_id
WHERE t.type IN ('docker', 'kubernetes') AND (t.role = 'builder' OR t.build_enabled)
  AND n.last_heartbeat_at >= sqlc.arg('heartbeat_after') AND NOT n.cordoned AND NOT n.draining
  -- 模式 B 的集群凭据不健康时控制面不调和构建 Pod（与实例调度相同）。
  AND NOT (t.access_mode = 'api' AND NOT EXISTS (
      SELECT 1 FROM target_k8s_credentials c WHERE c.tenant_id = t.tenant_id AND c.target_id = t.id AND c.healthy))
ORDER BY n.created_at, n.id;

-- name: ClaimImageBuild :one
-- 派发：排队中的构建进入 preparing 并记录构建机、截止时间与最终变体基座；并发派发时后到者得到 no rows。
UPDATE custom_image_builds
SET status = 'preparing', builder_target_id = sqlc.arg('builder_target_id'), builder_node_id = sqlc.arg('builder_node_id'),
    started_at = sqlc.arg('now'), deadline_at = sqlc.arg('deadline_at'), last_report_at = sqlc.arg('now'),
    image_repository = sqlc.arg('image_repository'),
    base_image_ref = COALESCE(sqlc.narg('base_image_ref'), base_image_ref),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status = 'queued'
RETURNING *;

-- name: RequeueImageBuild :execrows
UPDATE custom_image_builds
SET status = 'queued', builder_target_id = NULL, builder_node_id = NULL, started_at = NULL, deadline_at = NULL,
    last_report_at = NULL, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status = 'preparing'
  AND builder_node_id = sqlc.arg('builder_node_id');

-- name: GetImageBuildOfNode :one
SELECT * FROM custom_image_builds
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND builder_node_id = sqlc.arg('builder_node_id')
FOR UPDATE;

-- name: AdvanceImageBuild :one
UPDATE custom_image_builds SET status = sqlc.arg('status'), last_report_at = now(), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status IN ('preparing', 'building', 'scanning', 'publishing')
RETURNING *;

-- name: FinishImageBuild :one
-- image_ref 为空串时保留原值（重新扫描的构建在排队时就带着源构建的产物）。
UPDATE custom_image_builds
SET status = sqlc.arg('status'), error_code = sqlc.arg('error_code'), error = sqlc.arg('error'),
    image_ref = coalesce(nullif(sqlc.arg('image_ref')::text, ''), image_ref), added_bytes = sqlc.arg('added_bytes'),
    layers = sqlc.arg('layers'),
    finished_at = sqlc.arg('now'),
    build_seconds = greatest(0, ceil(extract(epoch FROM sqlc.arg('now')::timestamptz - coalesce(started_at, sqlc.arg('now')::timestamptz))))::integer,
    last_report_at = sqlc.arg('now'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status IN ('queued', 'preparing', 'building', 'scanning', 'publishing')
RETURNING *;

-- name: RequestImageBuildCancel :one
UPDATE custom_image_builds SET cancel_requested_at = coalesce(cancel_requested_at, sqlc.arg('now')), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status IN ('preparing', 'building', 'scanning', 'publishing')
RETURNING *;

-- name: ListOverdueImageBuilds :many
-- scope: platform 构建调度扫描超时的构建。
SELECT * FROM custom_image_builds
WHERE status IN ('preparing', 'building', 'scanning', 'publishing')
  AND (deadline_at < sqlc.arg('now')
       OR cancel_requested_at < sqlc.arg('cancel_before')
       OR last_report_at < sqlc.arg('lost_before'))
ORDER BY created_at, id
LIMIT 100;

-- name: TouchImageBuildsOfNode :execrows
-- scope: identity 构建机按节点证书中的节点 ID 回报进行中的构建。
UPDATE custom_image_builds SET last_report_at = sqlc.arg('now')
WHERE builder_node_id = sqlc.arg('builder_node_id') AND id = ANY(sqlc.arg('ids')::text[])
  AND status IN ('preparing', 'building', 'scanning', 'publishing');

-- name: RecordImageBuildLogBytes :exec
UPDATE custom_image_builds
SET log_bytes = log_bytes + sqlc.arg('bytes')::bigint, log_truncated = log_truncated OR sqlc.arg('truncated')::boolean,
    last_report_at = now(), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: AppendImageBuildLogChunk :one
WITH ins AS (
    INSERT INTO custom_image_build_logs (tenant_id, build_id, seq, chunk)
    VALUES (sqlc.arg('tenant_id'), sqlc.arg('build_id'), sqlc.arg('seq'), sqlc.arg('chunk'))
    ON CONFLICT (build_id, seq) DO NOTHING
    RETURNING 1
),
upd AS (
    UPDATE custom_image_builds
    SET log_bytes = log_bytes + sqlc.arg('bytes')::bigint,
        log_truncated = log_truncated OR sqlc.arg('truncated')::boolean,
        last_report_at = now(),
        updated_at = now()
    WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('build_id')
      AND EXISTS (SELECT 1 FROM ins)
    RETURNING 1
)
SELECT EXISTS (SELECT 1 FROM ins) AS inserted;

-- name: ListImageBuildLogs :many
SELECT seq, chunk FROM custom_image_build_logs
WHERE tenant_id = sqlc.arg('tenant_id') AND build_id = sqlc.arg('build_id') AND seq > sqlc.arg('after_seq')
ORDER BY seq
LIMIT sqlc.arg('max_rows');

-- name: DeleteExpiredImageBuildLogs :execrows
-- scope: platform 定期清理过期的构建日志。
DELETE FROM custom_image_build_logs
WHERE (build_id, seq) IN (
    SELECT o.build_id, o.seq FROM custom_image_build_logs o WHERE o.created_at < sqlc.arg('cutoff') LIMIT sqlc.arg('max_rows'));

-- name: TenantImageBuildSeconds :one
-- 仅计手动与修订触发的构建耗时（Runtime 自动重建不占配额）。
SELECT coalesce(sum(build_seconds), 0)::bigint FROM custom_image_builds
WHERE tenant_id = sqlc.arg('tenant_id') AND finished_at >= sqlc.arg('since') AND trigger IN ('manual', 'revision');

-- name: InsertImageBuildUsage :exec
INSERT INTO usage_events (tenant_id, project_id, user_id, instance_id, target_id, kind, started_at, cpu_millis, memory_bytes, value)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('project_id'), sqlc.arg('user_id'), sqlc.arg('build_id'), sqlc.arg('target_id'),
        'image_build', sqlc.arg('started_at'), sqlc.arg('cpu_millis'), sqlc.arg('memory_bytes'), sqlc.arg('seconds')::float8);

-- name: SetImageBuildScan :one
UPDATE custom_image_builds
SET scan_status = sqlc.arg('scan_status'), scan_summary = sqlc.arg('scan_summary'), scan_findings = sqlc.arg('scan_findings'),
    scan_db_version = sqlc.arg('scan_db_version'), scanned_at = sqlc.arg('scanned_at'), stripped_files = sqlc.arg('stripped_files'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status = 'built'
RETURNING *;

-- name: SetImageBuildOutcome :one
UPDATE custom_image_builds
SET status = sqlc.arg('status'), error_code = sqlc.arg('error_code'), error = sqlc.arg('error'),
    verification_status = sqlc.arg('verification_status'), verification_id = sqlc.narg('verification_id'),
    verification_exempt = sqlc.arg('verification_exempt'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status IN ('built', 'verifying', 'rejected')
RETURNING *;

-- name: WaiveImageBuildScan :one
UPDATE custom_image_builds
SET scan_status = 'waived', scan_waiver = sqlc.arg('waiver'), status = 'built', error_code = '', error = '', updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status = 'rejected' AND scan_status = 'blocked'
  AND error_code = 'IMAGE_SCAN_BLOCKED'
RETURNING *;

-- name: GetRevisionVerification :one
SELECT b.verification_id FROM custom_image_builds b
JOIN usable_custom_image_builds u ON u.tenant_id = b.tenant_id AND u.id = b.id
WHERE b.tenant_id = $1 AND b.custom_image_id = $2 AND b.revision = $3
  AND b.runtime_version_id = $4 AND b.verification_status = 'passed'
ORDER BY b.finished_at DESC NULLS LAST, b.id DESC
LIMIT 1 FOR SHARE OF u;

-- name: GetUsableCustomImageBuild :one
SELECT b.* FROM custom_image_builds b
JOIN usable_custom_image_builds u ON u.tenant_id = b.tenant_id AND u.id = b.id
WHERE b.tenant_id = $1 AND b.id = $2 AND u.runtime_status IN ('published', 'deprecated');

-- name: ListRetainedSandboxBases :many
-- 沙箱恢复时仍运行原摘要。重复扫描可共享产物，基础镜像与架构必须唯一。
SELECT DISTINCT b.base_image_ref, b.platform
FROM custom_image_builds b
JOIN custom_images img ON img.tenant_id = b.tenant_id AND img.id = b.custom_image_id
JOIN usable_custom_image_builds u ON u.tenant_id = b.tenant_id AND u.id = b.id
WHERE b.tenant_id = @tenant_id AND b.runtime_version_id = @runtime_version_id AND b.image_ref = @image_ref AND b.image_ref <> ''
  AND (img.project_id IS NULL OR img.project_id = @project_id::text)
  AND (b.project_id IS NULL OR b.project_id = @project_id::text)
  AND u.runtime_status IN ('published', 'deprecated')
LIMIT 2;

-- name: LockVerificationRuntime :one
SELECT metadata_revision, status FROM runtime_versions WHERE id = $1 FOR SHARE;

-- name: LockEphemeralEnsureRuntime :one
-- 验证用临时实例绑定到原始验证任务，普通评测实例没有验证记录。
SELECT rv.id FROM runtime_versions rv
JOIN ephemeral_instance_leases l ON l.tenant_id = sqlc.arg('tenant_id') AND l.instance_id = sqlc.arg('instance_id')
WHERE rv.id = sqlc.arg('runtime_version_id') AND rv.status <> 'blocked' AND l.state = 'active'
  AND (l.owner_kind = 'agent_eval' OR (l.owner_kind = 'runtime_verification' AND EXISTS (
    SELECT 1 FROM runtime_verifications v
    WHERE v.id = l.owner_ref_id AND v.tenant_id = l.tenant_id AND v.instance_id = l.instance_id
      AND v.runtime_version_id = rv.id AND v.metadata_revision = rv.metadata_revision
      AND v.custom_image_build_id IS NULL AND v.status = 'running'
  )))
FOR SHARE OF rv;

-- name: GetEnsureImageBuild :one
-- 验证中的镜像只能由该轮验证绑定的实例启动。
SELECT b.* FROM custom_image_builds b
WHERE b.tenant_id = sqlc.arg('tenant_id') AND b.id = sqlc.arg('id')
  AND b.custom_image_id = sqlc.arg('custom_image_id') AND b.runtime_version_id = sqlc.arg('runtime_version_id')
  AND b.image_ref = sqlc.arg('image_ref') AND (
    EXISTS (SELECT 1 FROM usable_custom_image_builds u WHERE u.tenant_id = b.tenant_id AND u.id = b.id
            AND u.runtime_status IN ('published', 'deprecated'))
    OR (b.status = 'verifying' AND b.verification_status = 'running' AND EXISTS (
        SELECT 1 FROM runtime_verifications v
        JOIN runtime_versions rv ON rv.id = v.runtime_version_id AND rv.metadata_revision = v.metadata_revision
        WHERE rv.status <> 'blocked' AND v.id = b.verification_id AND v.custom_image_build_id = b.id AND v.tenant_id = b.tenant_id
          AND v.runtime_version_id = b.runtime_version_id AND v.status = 'running' AND v.instance_id = sqlc.arg('instance_id')::text
    ))
  );

-- name: GetPublishableBuild :one
SELECT b.* FROM custom_image_builds b
JOIN usable_custom_image_builds u ON u.tenant_id = b.tenant_id AND u.id = b.id
WHERE b.tenant_id = $1 AND b.custom_image_id = $2 AND b.revision = $3 AND u.runtime_status = 'published'
ORDER BY b.finished_at DESC NULLS LAST, b.id DESC
LIMIT 1 FOR SHARE OF u;

-- name: GetLatestRevisionBuild :one
SELECT * FROM custom_image_builds
WHERE tenant_id = $1 AND custom_image_id = $2 AND revision = $3
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: PublishCustomImage :one
UPDATE custom_images SET published_revision = sqlc.arg('revision'), status = 'active', updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: DeprecateCustomImage :one
UPDATE custom_images SET status = 'deprecated', updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND status = 'active'
RETURNING *;

-- name: ListUntaggedImageBuilds :many
-- scope: platform 清扫任务扫描已完成但尚未打排查标签的构建。
SELECT b.id, b.tenant_id, b.custom_image_id, b.revision, b.runtime_version_id, b.platform, b.image_ref,
       COALESCE(b.finished_at, b.created_at)::timestamptz AS sort_at,
       rv.version AS runtime_version
FROM custom_image_builds b
JOIN runtime_versions rv ON rv.id = b.runtime_version_id
WHERE b.status = 'succeeded' AND b.image_tag = '' AND b.image_ref <> ''
  AND NOT EXISTS (
      SELECT 1 FROM custom_image_builds newer
      WHERE newer.tenant_id = b.tenant_id
        AND newer.custom_image_id = b.custom_image_id
        AND newer.status = 'succeeded'
        AND newer.image_tag = left(
            'r' || b.revision::text || '-' ||
            COALESCE(NULLIF(btrim(regexp_replace(rv.version, '[^A-Za-z0-9_.-]+', '-', 'g'), '-.'), ''), 'runtime') || '-' ||
            CASE WHEN strpos(b.platform, '/') > 0 THEN substr(b.platform, strpos(b.platform, '/') + 1) ELSE '' END,
            128
        )
        AND (COALESCE(newer.finished_at, newer.created_at), newer.id) > (COALESCE(b.finished_at, b.created_at), b.id)
  )
  AND (sqlc.narg('before_sort_at')::timestamptz IS NULL
       OR (COALESCE(b.finished_at, b.created_at), b.id) < (sqlc.narg('before_sort_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY COALESCE(b.finished_at, b.created_at) DESC, b.id DESC
LIMIT sqlc.arg('max_rows');

-- name: SetImageBuildTag :execrows
UPDATE custom_image_builds b
SET image_tag = sqlc.arg('image_tag'), updated_at = now()
WHERE b.tenant_id = sqlc.arg('tenant_id') AND b.id = sqlc.arg('id')
  AND NOT EXISTS (
      SELECT 1 FROM custom_image_builds newer
      WHERE newer.tenant_id = sqlc.arg('tenant_id')
        AND newer.custom_image_id = b.custom_image_id
        AND newer.status = 'succeeded'
        AND newer.image_tag = sqlc.arg('image_tag')
        AND (COALESCE(newer.finished_at, newer.created_at), newer.id) > (COALESCE(b.finished_at, b.created_at), b.id)
  );

-- name: ClearSupersededImageBuildTags :exec
UPDATE custom_image_builds older
SET image_tag = ''
FROM custom_image_builds cur
WHERE older.tenant_id = sqlc.arg('tenant_id')
  AND cur.tenant_id = sqlc.arg('tenant_id')
  AND cur.id = sqlc.arg('id')
  AND older.custom_image_id = cur.custom_image_id
  AND older.image_tag = sqlc.arg('image_tag')
  AND older.image_ref <> cur.image_ref
  AND (COALESCE(older.finished_at, older.created_at), older.id) < (COALESCE(cur.finished_at, cur.created_at), cur.id);

-- name: ListDuplicateImageBuildTagWinners :many
-- scope: platform 清扫任务扫描同一镜像下存在多条不同产物声明同一排查标签的记录，先修复仓库标签再清理旧声明。
WITH dup_groups AS (
    SELECT b.tenant_id, b.custom_image_id, b.image_tag
    FROM custom_image_builds b
    WHERE b.image_tag <> ''
      AND (sqlc.narg('after_tenant_id')::text IS NULL
           OR (b.tenant_id, b.custom_image_id, b.image_tag) > (sqlc.narg('after_tenant_id')::text, sqlc.narg('after_custom_image_id')::text, sqlc.narg('after_image_tag')::text))
    GROUP BY b.tenant_id, b.custom_image_id, b.image_tag
    HAVING bool_or(b.status = 'succeeded' AND b.image_ref <> '')
       AND min(b.image_ref) <> max(b.image_ref)
    ORDER BY b.tenant_id, b.custom_image_id, b.image_tag
    LIMIT sqlc.arg('max_rows')
)
SELECT w.id, w.tenant_id, w.custom_image_id, w.image_ref, w.image_tag
FROM dup_groups g
CROSS JOIN LATERAL (
    SELECT b.id, b.tenant_id, b.custom_image_id, b.image_ref, b.image_tag
    FROM custom_image_builds b
    WHERE b.tenant_id = g.tenant_id
      AND b.custom_image_id = g.custom_image_id
      AND b.image_tag = g.image_tag
      AND b.image_tag <> ''
      AND b.status = 'succeeded'
      AND b.image_ref <> ''
    ORDER BY COALESCE(b.finished_at, b.created_at) DESC, b.id DESC
    LIMIT 1
) w
ORDER BY w.tenant_id, w.custom_image_id, w.image_tag;

-- name: ClearDuplicateImageBuildTagsForWinner :exec
UPDATE custom_image_builds older
SET image_tag = ''
FROM custom_image_builds cur
WHERE older.tenant_id = sqlc.arg('tenant_id')
  AND cur.tenant_id = sqlc.arg('tenant_id')
  AND cur.id = sqlc.arg('id')
  AND cur.status = 'succeeded'
  AND cur.image_tag = sqlc.arg('image_tag')
  AND older.custom_image_id = cur.custom_image_id
  AND older.image_tag = sqlc.arg('image_tag')
  AND older.id <> cur.id
  AND older.image_ref <> cur.image_ref
  AND NOT EXISTS (
      SELECT 1 FROM custom_image_builds newer
      WHERE newer.tenant_id = sqlc.arg('tenant_id')
        AND newer.custom_image_id = cur.custom_image_id
        AND newer.status = 'succeeded'
        AND newer.image_tag = sqlc.arg('image_tag')
        AND (COALESCE(newer.finished_at, newer.created_at), newer.id) > (COALESCE(cur.finished_at, cur.created_at), cur.id)
  );

-- name: ListResolvableImageBuilds :many
SELECT b.id, b.runtime_version_id, b.platform, b.image_ref, b.finished_at,
       u.runtime_status, u.runtime_created_at
FROM custom_image_builds b
JOIN usable_custom_image_builds u ON u.tenant_id = b.tenant_id AND u.id = b.id
WHERE b.tenant_id = sqlc.arg('tenant_id') AND b.custom_image_id = sqlc.arg('custom_image_id') AND b.revision = sqlc.arg('revision')
  AND u.runtime_status IN ('published', 'deprecated')
ORDER BY b.finished_at DESC NULLS LAST, b.id DESC;

-- name: GetLatestImageBuildFor :one
SELECT * FROM custom_image_builds
WHERE tenant_id = sqlc.arg('tenant_id') AND custom_image_id = sqlc.arg('custom_image_id') AND revision = sqlc.arg('revision')
  AND runtime_version_id = sqlc.arg('runtime_version_id') AND platform = sqlc.arg('platform')
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: QueueImageBuild :one
-- 同一（镜像、修订、Runtime、架构）已有进行中构建时幂等忽略（返回 no rows）。
INSERT INTO custom_image_builds (
    id, tenant_id, project_id, custom_image_id, revision, runtime_version_id, base_image_ref, platform, trigger, created_by
) VALUES (
    sqlc.arg('id'), sqlc.arg('tenant_id'), sqlc.narg('project_id'), sqlc.arg('custom_image_id'), sqlc.arg('revision'),
    sqlc.arg('runtime_version_id'), sqlc.arg('base_image_ref'), sqlc.arg('platform'), sqlc.arg('trigger'), sqlc.narg('created_by')
)
ON CONFLICT (custom_image_id, revision, runtime_version_id, platform)
    WHERE status IN ('queued', 'preparing', 'building', 'scanning', 'publishing', 'verifying') DO NOTHING
RETURNING *;

-- name: ListAutoRebuildImages :many
-- scope: platform Runtime 发布后扫描开启自动重建的已发布镜像。
-- 不排除 deprecated 镜像：弃用镜像仍可能被已有实例使用，需要继续重建。
SELECT * FROM custom_images WHERE auto_rebuild AND published_revision IS NOT NULL ORDER BY tenant_id, id;

-- name: MarkImageInstancesForRevision :execrows
UPDATE agent_instances i
SET pending_image = jsonb_build_object('custom_image_id', i.custom_image_id)
                    || CASE WHEN sqlc.arg('when_idle')::boolean THEN '{"when_idle": true}'::jsonb ELSE '{}'::jsonb END,
    runtime_version_mutation_seq = i.runtime_version_mutation_seq + 1,
    last_runtime_rollout_id = '',
    updated_at = now()
WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.custom_image_id = sqlc.arg('custom_image_id') AND i.pending_image IS NULL
  AND i.state <> 'purged'
  AND (i.last_runtime_rollout_id = '' OR (i.pending_runtime_version_id IS NULL AND NOT EXISTS (
      SELECT 1 FROM runtime_rollout_instances ri
      JOIN runtime_rollouts r ON r.id = ri.rollout_id
      WHERE ri.tenant_id = i.tenant_id AND ri.instance_id = i.id AND ri.rollout_id = i.last_runtime_rollout_id
        AND ri.applied_mutation_seq = i.runtime_version_mutation_seq
        AND ((ri.status = 'waiting_image' AND r.status IN ('active', 'paused') AND r.rollback_status = '')
             OR (r.rollback_status = 'rolling_back' AND ri.rollback_state IN ('pending', 'waiting_active_op', 'rolling_back')))
  )))
  AND NOT EXISTS (SELECT 1 FROM runtime_verifications v WHERE v.tenant_id = i.tenant_id AND v.instance_id = i.id);

-- name: ListTenantImageDefaults :one
SELECT t.default_custom_image_id AS tenant_default, p.default_custom_image_id AS project_default, p.member_image_choice,
       p.standard_image_choice
FROM tenants t JOIN projects p ON p.tenant_id = t.id
WHERE t.id = sqlc.arg('tenant_id') AND p.id = sqlc.arg('project_id');

-- name: SetProjectImageSettings :one
UPDATE projects
SET default_custom_image_id = CASE WHEN sqlc.arg('set_default')::boolean THEN sqlc.narg('default_custom_image_id')::text
                                   ELSE default_custom_image_id END,
    member_image_choice = coalesce(sqlc.narg('member_image_choice'), member_image_choice),
    standard_image_choice = coalesce(sqlc.narg('standard_image_choice'), standard_image_choice),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id')
RETURNING *;

-- name: SetTenantDefaultCustomImage :exec
UPDATE tenants SET default_custom_image_id = sqlc.narg('custom_image_id'), updated_at = now() WHERE id = sqlc.arg('id');

-- name: ListUnnotifiedFailedAutoBuilds :many
-- scope: platform 扫描尚未发送失败通知的自动重建记录。
SELECT b.id, b.tenant_id, b.custom_image_id, b.revision, b.runtime_version_id, b.platform, b.status, b.error_code,
       i.name AS image_name, rv.version AS runtime_version
FROM custom_image_builds b
JOIN custom_images i ON i.id = b.custom_image_id
JOIN runtime_versions rv ON rv.id = b.runtime_version_id
WHERE b.failure_notified_at IS NULL AND b.trigger IN ('runtime_published', 'runtime_blocked') AND b.status IN ('failed', 'rejected')
ORDER BY b.finished_at, b.id
LIMIT 100;

-- name: MarkImageBuildFailureNotified :execrows
UPDATE custom_image_builds SET failure_notified_at = now()
WHERE tenant_id = $1 AND id = $2 AND failure_notified_at IS NULL;

-- name: MarkImageBuildFailuresNotifiedBatch :many
UPDATE custom_image_builds SET failure_notified_at = sqlc.arg('notified_at')::timestamptz
WHERE tenant_id = sqlc.arg('tenant_id') AND id = ANY(sqlc.arg('ids')::text[]) AND failure_notified_at IS NULL
RETURNING id;

-- name: ListPlatformImageBuilds :many
-- scope: platform 超级管理员查看跨租户镜像构建队列。
SELECT b.id, b.tenant_id, b.project_id, b.custom_image_id, b.revision, b.runtime_version_id, b.platform, b.trigger, b.status,
       b.error_code, b.scan_status, b.verification_status, b.builder_target_id, b.builder_node_id, b.added_bytes, b.build_seconds,
       b.started_at, b.finished_at, b.created_at, b.updated_at,
       t.slug AS tenant_slug, t.name AS tenant_name, ci.key AS custom_image_key, ci.name AS custom_image_name,
       rv.version AS runtime_version, coalesce(et.name, '')::text AS builder_target_name
FROM custom_image_builds b
JOIN tenants t ON t.id = b.tenant_id
JOIN custom_images ci ON ci.tenant_id = b.tenant_id AND ci.id = b.custom_image_id
JOIN runtime_versions rv ON rv.id = b.runtime_version_id
LEFT JOIN execution_targets et ON et.id = b.builder_target_id
WHERE (sqlc.narg('statuses')::text[] IS NULL OR b.status = ANY(sqlc.narg('statuses')::text[]))
  AND (sqlc.narg('tenant_id')::text IS NULL OR b.tenant_id = sqlc.narg('tenant_id'))
  AND (sqlc.narg('builder_target_id')::text IS NULL OR b.builder_target_id = sqlc.narg('builder_target_id'))
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (b.created_at, b.id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY b.created_at DESC, b.id DESC
LIMIT sqlc.arg('page_limit');

-- name: ListWhenIdleImageInstances :many
-- scope: platform 周期任务跨租户扫描待空闲生效的自定义镜像实例。
SELECT i.* FROM agent_instances i
WHERE (i.tenant_id = sqlc.arg('tenant_id') OR (SELECT app_platform_scope())) AND i.state = 'running'
  AND i.pending_image IS NOT NULL AND (i.pending_image ->> 'when_idle')::boolean IS TRUE
  AND i.id > sqlc.arg('after_id') ORDER BY i.id LIMIT sqlc.arg('max_rows');
