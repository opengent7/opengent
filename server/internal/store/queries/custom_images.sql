-- 自定义镜像（PRD §9.6，D-081，plan-custom-images.md CI1）：镜像定义、不可变修订与构建记录。

-- name: CreateCustomImage :one
INSERT INTO custom_images (id, tenant_id, project_id, key, name, description, auto_rebuild, allowed_project_ids, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, sqlc.arg('allowed_project_ids')::text[], $8)
RETURNING *;

-- name: GetCustomImage :one
SELECT * FROM custom_images WHERE tenant_id = $1 AND id = $2;

-- name: GetCustomImageForUpdate :one
SELECT * FROM custom_images WHERE tenant_id = $1 AND id = $2 FOR UPDATE;

-- name: ListCustomImages :many
-- 租户公用镜像在前，然后按项目与 key。
SELECT * FROM custom_images WHERE tenant_id = $1 ORDER BY project_id NULLS FIRST, key;

-- name: CountCustomImages :one
SELECT count(*) FROM custom_images WHERE tenant_id = $1;

-- name: CountProjectCustomImages :one
-- 项目自用镜像数（项目级配额 custom_images）。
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
-- 当前使用或待切换到该镜像的实例数（删除镜像前检查）。
SELECT count(*) FROM agent_instances
WHERE tenant_id = sqlc.arg('tenant_id')
  AND (custom_image_id = sqlc.arg('custom_image_id')::text OR pending_image ->> 'custom_image_id' = sqlc.arg('custom_image_id')::text);

-- name: CountTenantProjects :one
-- 校验项目 ID 都属于本租户。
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
-- 各镜像的最新修订号与待审批修订数（列表视图）。
SELECT custom_image_id,
       max(revision)::integer AS latest_revision,
       count(*) FILTER (WHERE approval_status = 'pending')::integer AS pending_revisions
FROM custom_image_revisions WHERE tenant_id = $1 GROUP BY custom_image_id;

-- name: ReviewCustomImageRevision :one
-- 审批只作用于待审批的修订；并发审批时后到者得到 no rows。
UPDATE custom_image_revisions
SET approval_status = sqlc.arg('approval_status'), reviewed_by = sqlc.arg('reviewed_by'), reviewed_at = now(),
    reject_reason = sqlc.arg('reject_reason'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND custom_image_id = sqlc.arg('custom_image_id') AND revision = sqlc.arg('revision')
  AND approval_status = 'pending'
RETURNING *;

-- name: CreateCustomImageBuild :one
-- 重新扫描（trigger = rescan）带源构建与其产物；其他构建 source_build_id 为空、image_ref 为空串。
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
-- 镜像的构建，最新的在前，按 (created_at, id) 倒序游标分页。
SELECT * FROM custom_image_builds
WHERE tenant_id = sqlc.arg('tenant_id') AND custom_image_id = sqlc.arg('custom_image_id')
  AND (sqlc.narg('before_created_at')::timestamptz IS NULL
       OR (created_at, id) < (sqlc.narg('before_created_at')::timestamptz, sqlc.narg('before_id')::text))
ORDER BY created_at DESC, id DESC
LIMIT sqlc.arg('page_limit');

-- name: GetPublishedRuntimeVersion :one
-- 构建可以选择的 Runtime 版本：已发布（不加锁，只读）。
SELECT * FROM runtime_versions WHERE (id = $1 OR version = $1) AND status = 'published';

-- 构建流水线（CI3，plan-custom-images.md 第四节）

-- name: ListQueuedImageBuilds :many
-- scope: platform 构建调度扫描排队中的构建（跨租户的构建队列）。
-- 平台作用域的派发任务：排队中的构建，按创建顺序游标读取；跳过已达并发上限的租户与当前无空闲构建槽位的架构，避免队头阻塞。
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
-- 平台作用域：各租户进行中（已派发）的构建数。
SELECT tenant_id, count(*)::integer AS active FROM custom_image_builds
WHERE status IN ('preparing', 'building', 'scanning', 'publishing') GROUP BY tenant_id;

-- name: ListImageBuilderNodes :many
-- scope: platform 构建派发任务跨租户扫描在线的构建机节点与集群。
-- 平台作用域：可以执行构建的 Docker 节点与 K8s / K3s 集群（CI7a，集群作为一个节点；构建机角色的目标，或标记了
-- build_enabled 的目标）及其进行中的构建数。是否可用（租户归属、沙箱运行时、架构、容量）由 domain.SelectBuilder 判定。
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
-- 派发：排队中的构建进入 preparing 并记录构建机与截止时间；并发派发时后到者得到 no rows。
UPDATE custom_image_builds
SET status = 'preparing', builder_target_id = sqlc.arg('builder_target_id'), builder_node_id = sqlc.arg('builder_node_id'),
    started_at = sqlc.arg('now'), deadline_at = sqlc.arg('deadline_at'), last_report_at = sqlc.arg('now'),
    image_repository = sqlc.arg('image_repository'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status = 'queued'
RETURNING *;

-- name: RequeueImageBuild :execrows
-- 指令没有送达构建机（节点离线）：放回队列，下一次派发重新选择构建机。
UPDATE custom_image_builds
SET status = 'queued', builder_target_id = NULL, builder_node_id = NULL, started_at = NULL, deadline_at = NULL,
    last_report_at = NULL, updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status = 'preparing'
  AND builder_node_id = sqlc.arg('builder_node_id');

-- name: GetImageBuildOfNode :one
-- 构建机回报时读取（加锁）：只能是派发给该节点的构建。
SELECT * FROM custom_image_builds
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND builder_node_id = sqlc.arg('builder_node_id')
FOR UPDATE;

-- name: AdvanceImageBuild :one
-- 进行中的阶段变化（preparing → building → scanning → publishing），由 domain.NextBuildStatus 判定合法后写入。
UPDATE custom_image_builds SET status = sqlc.arg('status'), last_report_at = now(), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status IN ('preparing', 'building', 'scanning', 'publishing')
RETURNING *;

-- name: FinishImageBuild :one
-- 构建结束（built / failed / rejected / cancelled）：记录结果、结束时间与构建耗时（派发到结束，控制面时钟）。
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
-- 取消进行中的构建：先记录请求，构建机回报 cancelled 或宽限期过后由清扫任务结束。
UPDATE custom_image_builds SET cancel_requested_at = coalesce(cancel_requested_at, sqlc.arg('now')), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status IN ('preparing', 'building', 'scanning', 'publishing')
RETURNING *;

-- name: ListOverdueImageBuilds :many
-- scope: platform 构建调度扫描超时的构建。
-- 平台作用域的清扫：超过截止时间、取消请求超过宽限期，或构建机长时间没有回报的进行中构建。
SELECT * FROM custom_image_builds
WHERE status IN ('preparing', 'building', 'scanning', 'publishing')
  AND (deadline_at < sqlc.arg('now')
       OR cancel_requested_at < sqlc.arg('cancel_before')
       OR last_report_at < sqlc.arg('lost_before'))
ORDER BY created_at, id
LIMIT 100;

-- name: TouchImageBuildsOfNode :execrows
-- scope: identity 构建机按节点证书中的节点 ID 回报进行中的构建。
-- 平台作用域：构建机心跳中列出的进行中构建（证明构建仍在执行），只更新派发给该节点的构建。
UPDATE custom_image_builds SET last_report_at = sqlc.arg('now')
WHERE builder_node_id = sqlc.arg('builder_node_id') AND id = ANY(sqlc.arg('ids')::text[])
  AND status IN ('preparing', 'building', 'scanning', 'publishing');

-- name: InsertImageBuildLog :execrows
-- 日志分块只追加；重复上报（相同 seq）忽略。
INSERT INTO custom_image_build_logs (tenant_id, build_id, seq, chunk) VALUES ($1, $2, $3, $4)
ON CONFLICT (build_id, seq) DO NOTHING;

-- name: RecordImageBuildLogBytes :exec
UPDATE custom_image_builds
SET log_bytes = log_bytes + sqlc.arg('bytes')::bigint, log_truncated = log_truncated OR sqlc.arg('truncated')::boolean,
    last_report_at = now(), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');

-- name: ListImageBuildLogs :many
SELECT seq, chunk FROM custom_image_build_logs
WHERE tenant_id = sqlc.arg('tenant_id') AND build_id = sqlc.arg('build_id') AND seq > sqlc.arg('after_seq')
ORDER BY seq
LIMIT sqlc.arg('max_rows');

-- name: DeleteExpiredImageBuildLogs :execrows
-- scope: platform 定期清理过期的构建日志。
-- 平台作用域的清扫：删除超过保留期的日志分块（每次一批）。
DELETE FROM custom_image_build_logs
WHERE (build_id, seq) IN (
    SELECT o.build_id, o.seq FROM custom_image_build_logs o WHERE o.created_at < sqlc.arg('cutoff') LIMIT sqlc.arg('max_rows'));

-- name: TenantImageBuildSeconds :one
-- 租户在 since 之后结束的、计入配额的构建耗时（只计手动与修订触发，第 45 项：Runtime 发布触发的自动重建不占配额）。
SELECT coalesce(sum(build_seconds), 0)::bigint FROM custom_image_builds
WHERE tenant_id = sqlc.arg('tenant_id') AND finished_at >= sqlc.arg('since') AND trigger IN ('manual', 'revision');

-- name: InsertImageBuildUsage :exec
-- 构建计量（usage_events.kind = image_build，value 为秒）：instance_id 记构建 ID，target_id 记构建机。
INSERT INTO usage_events (tenant_id, project_id, user_id, instance_id, target_id, kind, started_at, cpu_millis, memory_bytes, value)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('project_id'), sqlc.arg('user_id'), sqlc.arg('build_id'), sqlc.arg('target_id'),
        'image_build', sqlc.arg('started_at'), sqlc.arg('cpu_millis'), sqlc.arg('memory_bytes'), sqlc.arg('seconds')::float8);

-- 扫描、验证与发布（CI4，plan-custom-images.md 第六节）

-- name: SetImageBuildScan :one
-- 记录构建机上报的扫描结果与规范化时去掉的文件（构建刚结束为 built，或重新扫描的构建）。
UPDATE custom_image_builds
SET scan_status = sqlc.arg('scan_status'), scan_summary = sqlc.arg('scan_summary'), scan_findings = sqlc.arg('scan_findings'),
    scan_db_version = sqlc.arg('scan_db_version'), scanned_at = sqlc.arg('scanned_at'), stripped_files = sqlc.arg('stripped_files'),
    updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status = 'built'
RETURNING *;

-- name: SetImageBuildOutcome :one
-- 判定结果：succeeded（扫描通过或已豁免、验证通过或不需要）、verifying（等待验证实例）、rejected（扫描、配额或验证不通过）。
UPDATE custom_image_builds
SET status = sqlc.arg('status'), error_code = sqlc.arg('error_code'), error = sqlc.arg('error'),
    verification_status = sqlc.arg('verification_status'), verification_id = sqlc.narg('verification_id'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status IN ('built', 'verifying', 'rejected')
RETURNING *;

-- name: WaiveImageBuildScan :one
-- 豁免扫描阻断（租户管理员，必须填写原因）：只对被扫描策略拒绝的这一个构建有效。
UPDATE custom_image_builds
SET scan_status = 'waived', scan_waiver = sqlc.arg('waiver'), status = 'built', error_code = '', error = '', updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id') AND status = 'rejected' AND scan_status = 'blocked'
  AND error_code = 'IMAGE_SCAN_BLOCKED'
RETURNING *;

-- name: RevisionVerified :one
-- 修订是否已有通过在线验证的构建（第 42 项：每个修订只验证一次）。
SELECT EXISTS (
    SELECT 1 FROM custom_image_builds
    WHERE tenant_id = $1 AND custom_image_id = $2 AND revision = $3 AND verification_status = 'passed'
)::boolean;

-- name: GetPublishableBuild :one
-- 发布的前提：修订在仍为 published 的 Runtime 版本上有成功的构建（最近完成的一个）。
SELECT b.* FROM custom_image_builds b
JOIN runtime_versions rv ON rv.id = b.runtime_version_id
WHERE b.tenant_id = $1 AND b.custom_image_id = $2 AND b.revision = $3 AND b.status = 'succeeded' AND rv.status = 'published'
ORDER BY b.finished_at DESC NULLS LAST, b.id DESC
LIMIT 1;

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
-- 平台作用域：成功但还没有打排查标签的构建（清扫任务把 staging 产物再打 r<修订>-<Runtime 版本>-<架构> 标签），按完成时间倒序游标扫描并跳过已被同一排查标签的更新成功构建取代的记录。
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
WITH winners AS (
    SELECT DISTINCT ON (b.tenant_id, b.custom_image_id, b.image_tag)
           b.id, b.tenant_id, b.custom_image_id, b.image_ref, b.image_tag
    FROM custom_image_builds b
    WHERE b.status = 'succeeded' AND b.image_tag <> '' AND b.image_ref <> ''
    ORDER BY b.tenant_id, b.custom_image_id, b.image_tag, COALESCE(b.finished_at, b.created_at) DESC, b.id DESC
)
SELECT w.id, w.tenant_id, w.custom_image_id, w.image_ref, w.image_tag
FROM winners w
WHERE (sqlc.narg('after_tenant_id')::text IS NULL
       OR (w.tenant_id, w.custom_image_id, w.image_tag) > (sqlc.narg('after_tenant_id')::text, sqlc.narg('after_custom_image_id')::text, sqlc.narg('after_image_tag')::text))
  AND EXISTS (
      SELECT 1 FROM custom_image_builds older
      WHERE older.tenant_id = w.tenant_id
        AND older.custom_image_id = w.custom_image_id
        AND older.image_tag = w.image_tag
        AND older.id <> w.id
        AND older.image_ref <> w.image_ref
  )
ORDER BY w.tenant_id, w.custom_image_id, w.image_tag
LIMIT sqlc.arg('max_rows');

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

-- 实例接入与 Runtime 升级（CI5，plan-custom-images.md 3.2、3.3）

-- name: ListResolvableImageBuilds :many
-- 修订的成功构建及其 Runtime 版本（实例解析镜像）：只含 published / deprecated 的 Runtime，由 domain.PickImageBuild 选择。
SELECT b.id, b.runtime_version_id, b.platform, b.image_ref, b.finished_at,
       rv.status AS runtime_status, rv.created_at AS runtime_created_at
FROM custom_image_builds b
JOIN runtime_versions rv ON rv.id = b.runtime_version_id
WHERE b.tenant_id = sqlc.arg('tenant_id') AND b.custom_image_id = sqlc.arg('custom_image_id') AND b.revision = sqlc.arg('revision')
  AND b.status = 'succeeded' AND b.image_ref <> '' AND rv.status IN ('published', 'deprecated')
ORDER BY b.finished_at DESC NULLS LAST, b.id DESC;

-- name: GetLatestImageBuildFor :one
-- 修订在某个 Runtime 版本与架构上最近一次构建（判断是否在进行、是否失败）。
SELECT * FROM custom_image_builds
WHERE tenant_id = sqlc.arg('tenant_id') AND custom_image_id = sqlc.arg('custom_image_id') AND revision = sqlc.arg('revision')
  AND runtime_version_id = sqlc.arg('runtime_version_id') AND platform = sqlc.arg('platform')
ORDER BY created_at DESC, id DESC
LIMIT 1;

-- name: QueueImageBuild :one
-- 系统触发的构建（Runtime 发布、发布计划等待、Runtime 拉黑）：同一（镜像、修订、Runtime、架构）已有进行中的构建时不重复
-- 排队（得到 no rows）。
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
-- 平台作用域：随 Runtime 发布自动重建的镜像（有已发布修订；弃用的镜像仍被已有实例使用，同样重建）。
SELECT * FROM custom_images WHERE auto_rebuild AND published_revision IS NOT NULL ORDER BY tenant_id, id;

-- name: MarkImageInstancesForRevision :execrows
-- 修订发布后，使用该镜像的实例在下次启动时换到新修订的构建（plan 3.3"修订变更"，on-next-start）；when_idle 为真时（第 78 项）
-- 待生效标记带 when_idle，运行中的实例在构建就绪且空闲时由发布计划的周期任务重启生效。已有待生效镜像变更的实例与镜像验证
-- 实例不变。
UPDATE agent_instances i
SET pending_image = jsonb_build_object('custom_image_id', i.custom_image_id)
                    || CASE WHEN sqlc.arg('when_idle')::boolean THEN '{"when_idle": true}'::jsonb ELSE '{}'::jsonb END,
    updated_at = now()
WHERE i.tenant_id = sqlc.arg('tenant_id') AND i.custom_image_id = sqlc.arg('custom_image_id') AND i.pending_image IS NULL
  AND i.state <> 'purged'
  AND NOT EXISTS (SELECT 1 FROM runtime_verifications v WHERE v.tenant_id = i.tenant_id AND v.instance_id = i.id);

-- name: ListTenantImageDefaults :one
-- 租户默认镜像与项目的默认镜像、成员是否可选、成员能否显式选择标准镜像（创建实例时解析）。
SELECT t.default_custom_image_id AS tenant_default, p.default_custom_image_id AS project_default, p.member_image_choice,
       p.standard_image_choice
FROM tenants t JOIN projects p ON p.tenant_id = t.id
WHERE t.id = sqlc.arg('tenant_id') AND p.id = sqlc.arg('project_id');

-- name: SetProjectImageSettings :one
-- 项目默认镜像、是否允许成员选择与选择标准镜像（set_default 为假时不改默认镜像）。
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
-- 平台作用域：失败或被拒绝、还没有通知租户管理员的自动重建（Runtime 发布或拉黑触发）。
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

-- name: ListPlatformImageBuilds :many
-- scope: platform 超级管理员查看跨租户镜像构建队列。
-- 跨租户构建队列（平台作用域，超级管理员）：只含元数据，新的在前，按 (created_at, id) 倒序游标分页；
-- statuses / tenant_id / builder_target_id 为 NULL 表示不过滤。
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
-- 平台作用域：带 when_idle 待生效镜像变更的运行中实例（修订发布的 when_idle，第 78 项），按 ID 分页。
SELECT i.* FROM agent_instances i
WHERE (i.tenant_id = sqlc.arg('tenant_id') OR app_platform_scope()) AND i.state = 'running'
  AND i.pending_image IS NOT NULL AND (i.pending_image ->> 'when_idle')::boolean IS TRUE
  AND i.id > sqlc.arg('after_id') ORDER BY i.id LIMIT sqlc.arg('max_rows');
