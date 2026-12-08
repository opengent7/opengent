-- +goose Up
-- Runtime 镜像自描述元数据与自动登记设置（D-131，plan-runtime-provider-catalog.md Phase 1 PR 1.2）。
-- 纯加法列带默认值，向前兼容上一版本控制面。

ALTER TABLE runtime_versions
    ADD COLUMN installed_clis jsonb NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN manifest_source text NOT NULL DEFAULT 'manual'
        CHECK (manifest_source IN ('manual', 'image_labels', 'manifest', 'bootstrap'));

CREATE INDEX runtime_versions_image_ref_idx ON runtime_versions (image_ref);

ALTER TABLE platform_settings
    ADD COLUMN runtime_registration jsonb NOT NULL DEFAULT '{}'::jsonb;

-- +goose Down
ALTER TABLE platform_settings DROP COLUMN runtime_registration;
DROP INDEX IF EXISTS runtime_versions_image_ref_idx;
ALTER TABLE runtime_versions
    DROP COLUMN manifest_source,
    DROP COLUMN installed_clis;
