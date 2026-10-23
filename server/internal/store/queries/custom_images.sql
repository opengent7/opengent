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

-- ---------- 构建流水线（CI3，plan-custom-images.md 第四节） ----------

-- name: ListQueuedImageBuilds :many
-- 平台作用域的派发任务：排队中的构建，按创建顺序（跨租户；每租户并发由调用方按 CountActiveImageBuildsByTenant 限制）。
SELECT * FROM custom_image_builds WHERE status = 'queued' ORDER BY created_at, id LIMIT sqlc.arg('max_rows');

-- name: CountActiveImageBuildsByTenant :many
-- 平台作用域：各租户进行中（已派发）的构建数。
SELECT tenant_id, count(*)::integer AS active FROM custom_image_builds
WHERE status IN ('preparing', 'building', 'scanning', 'publishing') GROUP BY tenant_id;

-- name: ListImageBuilderNodes :many
-- 平台作用域：可以执行构建的 Docker 节点（构建机角色的目标，或标记了 build_enabled 的目标）及其进行中的构建数。
-- 是否可用（租户归属、沙箱运行时、架构、容量）由 domain.SelectBuilder 判定。
SELECT n.id, n.tenant_id, n.target_id, n.arch, n.sandbox_runtimes, n.capacity, n.created_at, t.role, t.build_enabled,
       (SELECT count(*) FROM custom_image_builds b
        WHERE b.builder_node_id = n.id AND b.status IN ('preparing', 'building', 'scanning', 'publishing'))::integer AS active_builds
FROM target_nodes n
JOIN execution_targets t ON t.tenant_id = n.tenant_id AND t.id = n.target_id
WHERE t.type = 'docker' AND (t.role = 'builder' OR t.build_enabled)
  AND n.last_heartbeat_at >= sqlc.arg('heartbeat_after') AND NOT n.cordoned AND NOT n.draining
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
-- 平台作用域的清扫：超过截止时间、取消请求超过宽限期，或构建机长时间没有回报的进行中构建。
SELECT * FROM custom_image_builds
WHERE status IN ('preparing', 'building', 'scanning', 'publishing')
  AND (deadline_at < sqlc.arg('now')
       OR cancel_requested_at < sqlc.arg('cancel_before')
       OR last_report_at < sqlc.arg('lost_before'))
ORDER BY created_at, id
LIMIT 100;

-- name: TouchImageBuildsOfNode :execrows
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

-- ---------- 扫描、验证与发布（CI4，plan-custom-images.md 第六节） ----------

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
-- 平台作用域：成功但还没有打排查标签的构建（清扫任务把 staging 产物再打 r<修订>-<Runtime 版本>-<架构> 标签）。
SELECT b.id, b.tenant_id, b.revision, b.platform, b.image_ref, rv.version AS runtime_version
FROM custom_image_builds b
JOIN runtime_versions rv ON rv.id = b.runtime_version_id
WHERE b.status = 'succeeded' AND b.image_tag = '' AND b.image_ref <> ''
ORDER BY b.finished_at, b.id
LIMIT sqlc.arg('max_rows');

-- name: SetImageBuildTag :exec
UPDATE custom_image_builds SET image_tag = sqlc.arg('image_tag'), updated_at = now()
WHERE tenant_id = sqlc.arg('tenant_id') AND id = sqlc.arg('id');
