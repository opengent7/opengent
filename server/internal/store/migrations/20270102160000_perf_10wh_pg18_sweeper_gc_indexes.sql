-- +goose Up
-- PG18 清扫任务与自定义镜像回收局部索引（10WH Round 2 Track R2-7，全量仅增不改）。
-- 1. ListPrunedSandboxTemplates / LockPrunedSandboxTemplate / CountLiveBuildsWithImageRef / ListRetainedSandboxBases：
--    按 (tenant_id, image_ref, status) 精准定位带产物的自定义镜像构建，消除 custom_image_builds 全表扫描。
CREATE INDEX IF NOT EXISTS custom_image_builds_tenant_image_ref
    ON custom_image_builds (tenant_id, image_ref, status)
    WHERE image_ref <> '';

-- 2. SweepImageBuildReferences / MarkImageBuildPruned：
--    拆分三路 OR 实例引用检查为 3 个极小局部索引，仅覆盖未彻底清除且携带对应镜像引用的实例。
CREATE INDEX IF NOT EXISTS agent_instances_tenant_custom_build_live
    ON agent_instances (tenant_id, custom_image_build_id)
    WHERE custom_image_build_id IS NOT NULL AND state <> 'purged';

CREATE INDEX IF NOT EXISTS agent_instances_tenant_pending_build_live
    ON agent_instances (tenant_id, (pending_image ->> 'custom_image_build_id'))
    WHERE pending_image IS NOT NULL AND state <> 'purged';

CREATE INDEX IF NOT EXISTS agent_instances_tenant_sandbox_image_live
    ON agent_instances (tenant_id, sandbox_image, sandbox_runtime_version_id)
    WHERE sandbox_image IS NOT NULL AND state <> 'purged';

-- +goose Down
DROP INDEX IF EXISTS agent_instances_tenant_sandbox_image_live;
DROP INDEX IF EXISTS agent_instances_tenant_pending_build_live;
DROP INDEX IF EXISTS agent_instances_tenant_custom_build_live;
DROP INDEX IF EXISTS custom_image_builds_tenant_image_ref;
