-- +goose Up
-- 自定义镜像的实例接入与 Runtime 升级（CI5，plan-custom-images.md 3.2、3.3）。
-- 发布计划：使用自定义镜像、但镜像在目标 Runtime 上还没有可用构建的实例记为 waiting_image（不计入失败率），
-- 构建成功后由发布计划的清扫任务继续（回到 pending）。
ALTER TABLE runtime_rollout_instances DROP CONSTRAINT runtime_rollout_instances_status_check;
ALTER TABLE runtime_rollout_instances ADD CONSTRAINT runtime_rollout_instances_status_check
    CHECK (status IN ('pending', 'waiting_image', 'upgrading', 'applied', 'failed'));

-- 按"镜像 × 修订 × Runtime × 架构"查找可用构建（实例解析、发布计划与拉黑回退）。
CREATE INDEX custom_image_builds_resolve ON custom_image_builds (tenant_id, custom_image_id, revision, runtime_version_id, platform);

-- 待生效的镜像变更（:upgrade 换镜像、修订发布、拉黑回退）：控制器在下次启动时解析。
CREATE INDEX agent_instances_pending_image ON agent_instances ((pending_image ->> 'custom_image_id'))
    WHERE pending_image IS NOT NULL;

-- Runtime 发布 / 拉黑触发的自动重建失败时通知租户管理员（只通知一次）。
ALTER TABLE custom_image_builds ADD COLUMN failure_notified_at timestamptz;
CREATE INDEX custom_image_builds_failure_unnotified ON custom_image_builds (finished_at)
    WHERE failure_notified_at IS NULL AND trigger IN ('runtime_published', 'runtime_blocked') AND status IN ('failed', 'rejected');

-- +goose Down
DROP INDEX custom_image_builds_failure_unnotified;
ALTER TABLE custom_image_builds DROP COLUMN failure_notified_at;
DROP INDEX agent_instances_pending_image;
DROP INDEX custom_image_builds_resolve;
UPDATE runtime_rollout_instances SET status = 'pending' WHERE status = 'waiting_image';
ALTER TABLE runtime_rollout_instances DROP CONSTRAINT runtime_rollout_instances_status_check;
ALTER TABLE runtime_rollout_instances ADD CONSTRAINT runtime_rollout_instances_status_check
    CHECK (status IN ('pending', 'upgrading', 'applied', 'failed'));
