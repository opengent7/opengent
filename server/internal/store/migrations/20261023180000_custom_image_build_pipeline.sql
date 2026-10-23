-- +goose Up
-- 自定义镜像构建流水线（CI3，plan-custom-images.md 第四节）：构建机上的一次性构建、日志、超时与取消、构建分钟计量。
-- built：publish 已把产物推送到 staging 标签（image_ref 按 digest），扫描与验证（CI4）之后才变为 succeeded。
ALTER TABLE custom_image_builds DROP CONSTRAINT custom_image_builds_status_check;
ALTER TABLE custom_image_builds ADD CONSTRAINT custom_image_builds_status_check CHECK (status IN (
    'queued', 'preparing', 'building', 'scanning', 'publishing', 'verifying',
    'built', 'succeeded', 'failed', 'rejected', 'cancelled', 'pruned'));
ALTER TABLE custom_image_builds ADD CONSTRAINT custom_image_builds_built_ref CHECK (status <> 'built' OR image_ref <> '');

ALTER TABLE custom_image_builds
    -- 整次构建的截止时间（派发时按平台设置计算）；超过后控制面取消并标记 BUILD_TIMEOUT。
    ADD COLUMN deadline_at timestamptz,
    -- 取消请求的时间：进行中的构建先通知构建机，构建机回报或宽限期过后标记 cancelled。
    ADD COLUMN cancel_requested_at timestamptz,
    -- 构建机最近一次回报该构建的时间（阶段变化、日志或心跳中的进行中列表）。
    ADD COLUMN last_report_at timestamptz,
    -- 构建耗时（秒，派发到结束，控制面时钟），计入构建分钟配额（只计手动与修订触发的构建，第 45 项）。
    ADD COLUMN build_seconds integer NOT NULL DEFAULT 0 CHECK (build_seconds >= 0),
    -- 推送目标（host/repo，派发时按租户与镜像 key 确定）；产物记为 image_repository@digest。
    ADD COLUMN image_repository text NOT NULL DEFAULT '';

-- 派发：按创建顺序取排队中的构建（平台作用域，跨租户轮转由调用方按租户并发限制）。
CREATE INDEX custom_image_builds_queued ON custom_image_builds (created_at, id) WHERE status = 'queued';
-- 进行中的构建：按构建机节点统计容量、按截止时间清扫。
CREATE INDEX custom_image_builds_active ON custom_image_builds (builder_node_id, deadline_at)
    WHERE status IN ('preparing', 'building', 'publishing');
-- 构建分钟用量：按租户与结束时间求和。
CREATE INDEX custom_image_builds_finished ON custom_image_builds (tenant_id, finished_at) WHERE finished_at IS NOT NULL;

-- +goose Down
DROP INDEX custom_image_builds_finished;
DROP INDEX custom_image_builds_active;
DROP INDEX custom_image_builds_queued;
ALTER TABLE custom_image_builds DROP COLUMN image_repository, DROP COLUMN build_seconds, DROP COLUMN last_report_at, DROP COLUMN cancel_requested_at,
    DROP COLUMN deadline_at;
UPDATE custom_image_builds SET status = 'failed', error_code = 'DOWNGRADED' WHERE status = 'built';
ALTER TABLE custom_image_builds DROP CONSTRAINT custom_image_builds_built_ref;
ALTER TABLE custom_image_builds DROP CONSTRAINT custom_image_builds_status_check;
ALTER TABLE custom_image_builds ADD CONSTRAINT custom_image_builds_status_check CHECK (status IN (
    'queued', 'preparing', 'building', 'scanning', 'publishing', 'verifying',
    'succeeded', 'failed', 'rejected', 'cancelled', 'pruned'));
