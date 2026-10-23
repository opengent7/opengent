-- +goose Up
-- 自定义镜像的扫描、验证、发布与回收（CI4，plan-custom-images.md 第五、六节）。
-- 构建机在推送前完成结构检查、规范化、冒烟与 Trivy 扫描（构建阶段增加 scanning），控制面按租户策略与平台下限判定扫描
-- 结果，再按需要用构建产物建验证实例（runtime_verifications 泛化），通过后构建为 succeeded，才能发布。

-- 漏洞明细（构建机解析 Trivy 报告后上报的固定字段，最多 3000 条：严重级别、包、版本、修复版本、所在层是否为基础层）。
-- scanned_at 是扫描完成时间；source_build_id 指向重新扫描的源构建（trigger = rescan，产物与源构建相同）；
-- image_tag 是成功后打在仓库中的排查标签（r<修订>-<Runtime 版本>-<架构>，回收时随 manifest 删除）。
ALTER TABLE custom_image_builds
    ADD COLUMN scan_findings jsonb NOT NULL DEFAULT '[]',
    ADD COLUMN scanned_at timestamptz,
    ADD COLUMN source_build_id text REFERENCES custom_image_builds (id) ON DELETE SET NULL,
    ADD COLUMN image_tag text NOT NULL DEFAULT '';
CREATE INDEX custom_image_builds_source ON custom_image_builds (source_build_id) WHERE source_build_id IS NOT NULL;
-- 重新扫描必须指向源构建；产物在排队时就已确定。
ALTER TABLE custom_image_builds ADD CONSTRAINT custom_image_builds_rescan_source
    CHECK (trigger <> 'rescan' OR (source_build_id IS NOT NULL AND image_ref <> ''));
ALTER TABLE custom_image_builds ADD CONSTRAINT custom_image_builds_verifying_ref CHECK (status <> 'verifying' OR image_ref <> '');

-- 进行中的构建增加 scanning 阶段（preparing → building → scanning → publishing）。
DROP INDEX custom_image_builds_active;
CREATE INDEX custom_image_builds_active ON custom_image_builds (builder_node_id, deadline_at)
    WHERE status IN ('preparing', 'building', 'scanning', 'publishing');
-- 回收：仍有产物的构建（成功、被扫描或检查拒绝、验证失败、CI3 遗留的 built）都可能在不再被引用 7 天后回收。
DROP INDEX custom_image_builds_unreferenced;
CREATE INDEX custom_image_builds_unreferenced ON custom_image_builds (unreferenced_since)
    WHERE unreferenced_since IS NOT NULL AND status IN ('succeeded', 'built', 'rejected', 'failed');
-- 存储用量：按租户取仍有产物的构建（新增层按 digest 去重）。
CREATE INDEX custom_image_builds_stored ON custom_image_builds (tenant_id)
    WHERE image_ref <> '' AND status IN ('built', 'verifying', 'succeeded', 'rejected', 'failed');

-- 镜像验证复用 Runtime 验证（D-070 泛化）：custom_image_build_id 非空表示用该构建的产物建验证实例。Runtime 验证的
-- "同一 Runtime 版本只有一个进行中"只约束 Runtime 验证；镜像验证按构建唯一。平台元数据，不加跨作用域外键。
ALTER TABLE runtime_verifications ADD COLUMN custom_image_build_id text;
DROP INDEX runtime_verifications_in_progress;
CREATE UNIQUE INDEX runtime_verifications_in_progress ON runtime_verifications (runtime_version_id)
    WHERE custom_image_build_id IS NULL AND status IN ('pending', 'running');
CREATE UNIQUE INDEX runtime_verifications_image_in_progress ON runtime_verifications (custom_image_build_id)
    WHERE custom_image_build_id IS NOT NULL AND status IN ('pending', 'running');
CREATE INDEX runtime_verifications_image ON runtime_verifications (custom_image_build_id) WHERE custom_image_build_id IS NOT NULL;

-- +goose Down
DROP INDEX runtime_verifications_image;
DROP INDEX runtime_verifications_image_in_progress;
DROP INDEX runtime_verifications_in_progress;
DELETE FROM runtime_verifications WHERE custom_image_build_id IS NOT NULL;
CREATE UNIQUE INDEX runtime_verifications_in_progress ON runtime_verifications (runtime_version_id) WHERE status IN ('pending', 'running');
ALTER TABLE runtime_verifications DROP COLUMN custom_image_build_id;

DROP INDEX custom_image_builds_stored;
DROP INDEX custom_image_builds_unreferenced;
CREATE INDEX custom_image_builds_unreferenced ON custom_image_builds (unreferenced_since)
    WHERE unreferenced_since IS NOT NULL AND status = 'succeeded';
-- 旧版本只认识 preparing / building / publishing：进行中的 scanning 构建按失败结束，verifying 的构建也按失败结束。
UPDATE custom_image_builds SET status = 'failed', error_code = 'DOWNGRADED', finished_at = coalesce(finished_at, now())
WHERE status IN ('scanning', 'verifying');
DROP INDEX custom_image_builds_active;
CREATE INDEX custom_image_builds_active ON custom_image_builds (builder_node_id, deadline_at)
    WHERE status IN ('preparing', 'building', 'publishing');
ALTER TABLE custom_image_builds DROP CONSTRAINT custom_image_builds_verifying_ref;
ALTER TABLE custom_image_builds DROP CONSTRAINT custom_image_builds_rescan_source;
DROP INDEX custom_image_builds_source;
ALTER TABLE custom_image_builds DROP COLUMN image_tag, DROP COLUMN source_build_id, DROP COLUMN scanned_at, DROP COLUMN scan_findings;
