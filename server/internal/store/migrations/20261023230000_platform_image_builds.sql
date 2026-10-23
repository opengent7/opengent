-- +goose Up
-- 跨租户构建队列（CI6c，listPlatformImageBuilds）：超级管理员按创建时间倒序翻页，不限租户。
CREATE INDEX custom_image_builds_created ON custom_image_builds (created_at DESC, id DESC);

-- +goose Down
DROP INDEX custom_image_builds_created;
