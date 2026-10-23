-- +goose Up
-- 平台镜像仓库的拉取凭据与回收（自定义镜像 CI2，plan-custom-images.md 第五节）。
-- 机器人凭据的明文需要反复写入 K8s 命名空间的拉取 Secret 与沙箱平台的创建请求，因此除哈希（token 接口校验）外
-- 再以 Secret Box 信封加密保存（purpose 绑定租户、目标与凭据 ID）。CI1 只建了表，没有写入过数据。
DELETE FROM registry_robot_credentials;
ALTER TABLE registry_robot_credentials ADD COLUMN secret_enc bytea NOT NULL;
-- 轮换时旧凭据不吊销，保留到自身过期：同一租户在该目标上的其他命名空间仍可能引用它（只在下一次 Ensure 时更新）。
-- 签发由按（租户、目标）的事务级 advisory lock 串行化，读取取最晚过期的未吊销凭据。
CREATE INDEX registry_robot_credentials_valid ON registry_robot_credentials (tenant_id, target_id, expires_at DESC)
    WHERE revoked_at IS NULL;

-- 构建产物不再被保留规则引用的起始时间（回收任务维护）：超过 7 天后删除仓库中的 manifest 并标记 pruned。
ALTER TABLE custom_image_builds ADD COLUMN unreferenced_since timestamptz;
CREATE INDEX custom_image_builds_unreferenced ON custom_image_builds (unreferenced_since)
    WHERE unreferenced_since IS NOT NULL AND status = 'succeeded';

-- +goose Down
DROP INDEX custom_image_builds_unreferenced;
ALTER TABLE custom_image_builds DROP COLUMN unreferenced_since;
DROP INDEX registry_robot_credentials_valid;
ALTER TABLE registry_robot_credentials DROP COLUMN secret_enc;
