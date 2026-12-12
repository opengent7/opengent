-- +goose Up
-- 项目删除级联清理（BUG-7）：
-- 1. 补齐 7 个缺失 ON DELETE CASCADE 的外键，避免删除仅含 purged 实例的历史项目时触发 23503 外键冲突。
--    保留 instance_recoveries 指向 snapshots (tenant_id, instance_id, id) 的 2 个 NO ACTION 外键（D-068），
--    防止直接删快照绕过未完成恢复保护；级联删项目/实例/租户时同语句一并删除 instance_recoveries 行，满足约束。
-- 2. 为 6 张使用空串哨兵 project_id='' 的表增加生成列 project_ref_id 与复合外键 (tenant_id, project_ref_id)，
--    项目删除时自动级联清理项目级记录且保持向后兼容（旧版本仍只读写 project_id）。
-- 注意：绝不修改 secrets / model_providers / instance_classes 的 allowed_project_ids（空数组 '{}' 表示对全部项目开放）。
SELECT set_config('app.platform_scope', 'true', true);

ALTER TABLE instance_tunnel_tokens
    DROP CONSTRAINT instance_tunnel_tokens_instance_id_fkey,
    ADD CONSTRAINT instance_tunnel_tokens_instance_id_fkey
        FOREIGN KEY (instance_id) REFERENCES agent_instances (id) ON DELETE CASCADE;

ALTER TABLE snapshots
    DROP CONSTRAINT snapshots_instance_id_fkey,
    ADD CONSTRAINT snapshots_instance_id_fkey
        FOREIGN KEY (instance_id) REFERENCES agent_instances (id) ON DELETE CASCADE;

ALTER TABLE snapshot_packs
    DROP CONSTRAINT snapshot_packs_instance_id_fkey,
    ADD CONSTRAINT snapshot_packs_instance_id_fkey
        FOREIGN KEY (instance_id) REFERENCES agent_instances (id) ON DELETE CASCADE;

ALTER TABLE snapshot_pack_refs
    DROP CONSTRAINT snapshot_pack_refs_pack_id_fkey,
    ADD CONSTRAINT snapshot_pack_refs_pack_id_fkey
        FOREIGN KEY (pack_id) REFERENCES snapshot_packs (id) ON DELETE CASCADE;

ALTER TABLE instance_recoveries
    DROP CONSTRAINT instance_recoveries_instance_id_fkey,
    DROP CONSTRAINT instance_recoveries_project_id_fkey,
    DROP CONSTRAINT instance_recoveries_tenant_id_fkey,
    ADD CONSTRAINT instance_recoveries_instance_id_fkey
        FOREIGN KEY (instance_id) REFERENCES agent_instances (id) ON DELETE CASCADE,
    ADD CONSTRAINT instance_recoveries_project_id_fkey
        FOREIGN KEY (project_id) REFERENCES projects (id) ON DELETE CASCADE,
    ADD CONSTRAINT instance_recoveries_tenant_id_fkey
        FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE;

-- 清理历史遗留的项目级孤儿行（项目已删除但空串哨兵表未级联）。
DELETE FROM secrets r
WHERE r.project_id <> ''
  AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.tenant_id = r.tenant_id AND p.id = r.project_id);

DELETE FROM capability_assignments r
WHERE r.project_id <> ''
  AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.tenant_id = r.tenant_id AND p.id = r.project_id);

DELETE FROM skills r
WHERE r.project_id <> ''
  AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.tenant_id = r.tenant_id AND p.id = r.project_id);

DELETE FROM mcp_servers r
WHERE r.project_id <> ''
  AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.tenant_id = r.tenant_id AND p.id = r.project_id);

DELETE FROM instructions r
WHERE r.project_id <> ''
  AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.tenant_id = r.tenant_id AND p.id = r.project_id);

DELETE FROM subagents r
WHERE r.project_id <> ''
  AND NOT EXISTS (SELECT 1 FROM projects p WHERE p.tenant_id = r.tenant_id AND p.id = r.project_id);

ALTER TABLE secrets
    ADD COLUMN project_ref_id text GENERATED ALWAYS AS (CASE WHEN project_id <> '' THEN project_id END) STORED,
    ADD CONSTRAINT secrets_project_fk FOREIGN KEY (tenant_id, project_ref_id)
        REFERENCES projects (tenant_id, id) ON DELETE CASCADE;
CREATE INDEX secrets_tenant_project_ref ON secrets (tenant_id, project_ref_id) WHERE project_ref_id IS NOT NULL;

ALTER TABLE capability_assignments
    ADD COLUMN project_ref_id text GENERATED ALWAYS AS (CASE WHEN project_id <> '' THEN project_id END) STORED,
    ADD CONSTRAINT capability_assignments_project_fk FOREIGN KEY (tenant_id, project_ref_id)
        REFERENCES projects (tenant_id, id) ON DELETE CASCADE;
CREATE INDEX capability_assignments_tenant_project_ref ON capability_assignments (tenant_id, project_ref_id) WHERE project_ref_id IS NOT NULL;

ALTER TABLE skills
    ADD COLUMN project_ref_id text GENERATED ALWAYS AS (CASE WHEN project_id <> '' THEN project_id END) STORED,
    ADD CONSTRAINT skills_project_fk FOREIGN KEY (tenant_id, project_ref_id)
        REFERENCES projects (tenant_id, id) ON DELETE CASCADE;
CREATE INDEX skills_tenant_project_ref ON skills (tenant_id, project_ref_id) WHERE project_ref_id IS NOT NULL;

ALTER TABLE mcp_servers
    ADD COLUMN project_ref_id text GENERATED ALWAYS AS (CASE WHEN project_id <> '' THEN project_id END) STORED,
    ADD CONSTRAINT mcp_servers_project_fk FOREIGN KEY (tenant_id, project_ref_id)
        REFERENCES projects (tenant_id, id) ON DELETE CASCADE;
CREATE INDEX mcp_servers_tenant_project_ref ON mcp_servers (tenant_id, project_ref_id) WHERE project_ref_id IS NOT NULL;

ALTER TABLE instructions
    ADD COLUMN project_ref_id text GENERATED ALWAYS AS (CASE WHEN project_id <> '' THEN project_id END) STORED,
    ADD CONSTRAINT instructions_project_fk FOREIGN KEY (tenant_id, project_ref_id)
        REFERENCES projects (tenant_id, id) ON DELETE CASCADE;
CREATE INDEX instructions_tenant_project_ref ON instructions (tenant_id, project_ref_id) WHERE project_ref_id IS NOT NULL;

ALTER TABLE subagents
    ADD COLUMN project_ref_id text GENERATED ALWAYS AS (CASE WHEN project_id <> '' THEN project_id END) STORED,
    ADD CONSTRAINT subagents_project_fk FOREIGN KEY (tenant_id, project_ref_id)
        REFERENCES projects (tenant_id, id) ON DELETE CASCADE;
CREATE INDEX subagents_tenant_project_ref ON subagents (tenant_id, project_ref_id) WHERE project_ref_id IS NOT NULL;

-- +goose Down
-- 已清理的历史孤儿行不会在回滚时复活；仅移除新增生成列与外键，并将 7 个外键恢复为原 NO ACTION 定义。
DROP INDEX subagents_tenant_project_ref;
ALTER TABLE subagents DROP COLUMN project_ref_id;

DROP INDEX instructions_tenant_project_ref;
ALTER TABLE instructions DROP COLUMN project_ref_id;

DROP INDEX mcp_servers_tenant_project_ref;
ALTER TABLE mcp_servers DROP COLUMN project_ref_id;

DROP INDEX skills_tenant_project_ref;
ALTER TABLE skills DROP COLUMN project_ref_id;

DROP INDEX capability_assignments_tenant_project_ref;
ALTER TABLE capability_assignments DROP COLUMN project_ref_id;

DROP INDEX secrets_tenant_project_ref;
ALTER TABLE secrets DROP COLUMN project_ref_id;

ALTER TABLE instance_recoveries
    DROP CONSTRAINT instance_recoveries_tenant_id_fkey,
    DROP CONSTRAINT instance_recoveries_project_id_fkey,
    DROP CONSTRAINT instance_recoveries_instance_id_fkey,
    ADD CONSTRAINT instance_recoveries_instance_id_fkey
        FOREIGN KEY (instance_id) REFERENCES agent_instances (id),
    ADD CONSTRAINT instance_recoveries_tenant_id_fkey
        FOREIGN KEY (tenant_id) REFERENCES tenants (id),
    ADD CONSTRAINT instance_recoveries_project_id_fkey
        FOREIGN KEY (project_id) REFERENCES projects (id);

ALTER TABLE snapshot_pack_refs
    DROP CONSTRAINT snapshot_pack_refs_pack_id_fkey,
    ADD CONSTRAINT snapshot_pack_refs_pack_id_fkey
        FOREIGN KEY (pack_id) REFERENCES snapshot_packs (id);

ALTER TABLE snapshot_packs
    DROP CONSTRAINT snapshot_packs_instance_id_fkey,
    ADD CONSTRAINT snapshot_packs_instance_id_fkey
        FOREIGN KEY (instance_id) REFERENCES agent_instances (id);

ALTER TABLE snapshots
    DROP CONSTRAINT snapshots_instance_id_fkey,
    ADD CONSTRAINT snapshots_instance_id_fkey
        FOREIGN KEY (instance_id) REFERENCES agent_instances (id);

ALTER TABLE instance_tunnel_tokens
    DROP CONSTRAINT instance_tunnel_tokens_instance_id_fkey,
    ADD CONSTRAINT instance_tunnel_tokens_instance_id_fkey
        FOREIGN KEY (instance_id) REFERENCES agent_instances (id);
