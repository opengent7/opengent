-- +goose Up
-- 用生成列为多态 scope_id 建立真正的外键：旧版本仍只写 level/scope_id，
-- 删除与并发策略写入由 PostgreSQL 外键锁协调，避免仅在服务层清理留下竞态。
SELECT set_config('app.platform_scope', 'true', true);

-- 清理旧版本已经留下的孤儿策略，包括项目删除时级联删除实例留下的实例策略。
DELETE FROM lifecycle_policies p
WHERE (p.level = 'project' AND NOT EXISTS (
    SELECT 1 FROM projects r WHERE r.tenant_id = p.tenant_id AND r.id = p.scope_id
)) OR (p.level = 'target' AND NOT EXISTS (
    SELECT 1 FROM execution_targets r WHERE r.tenant_id = p.tenant_id AND r.id = p.scope_id
)) OR (p.level = 'instance_class' AND NOT EXISTS (
    SELECT 1 FROM instance_classes r WHERE r.tenant_id = p.tenant_id AND r.id = p.scope_id
)) OR (p.level = 'instance' AND NOT EXISTS (
    SELECT 1 FROM agent_instances r WHERE r.tenant_id = p.tenant_id AND r.id = p.scope_id
));

CREATE UNIQUE INDEX projects_tenant_id_id ON projects (tenant_id, id);
CREATE UNIQUE INDEX execution_targets_tenant_id_id ON execution_targets (tenant_id, id);
CREATE UNIQUE INDEX instance_classes_tenant_id_id ON instance_classes (tenant_id, id);
CREATE UNIQUE INDEX agent_instances_tenant_id_id ON agent_instances (tenant_id, id);

ALTER TABLE lifecycle_policies
    ADD COLUMN project_id text GENERATED ALWAYS AS (CASE WHEN level = 'project' THEN scope_id END) STORED,
    ADD COLUMN target_id text GENERATED ALWAYS AS (CASE WHEN level = 'target' THEN scope_id END) STORED,
    ADD COLUMN instance_class_id text GENERATED ALWAYS AS (CASE WHEN level = 'instance_class' THEN scope_id END) STORED,
    ADD COLUMN instance_id text GENERATED ALWAYS AS (CASE WHEN level = 'instance' THEN scope_id END) STORED,
    ADD CONSTRAINT lifecycle_policies_project_fk FOREIGN KEY (tenant_id, project_id)
        REFERENCES projects (tenant_id, id) ON DELETE CASCADE,
    ADD CONSTRAINT lifecycle_policies_target_fk FOREIGN KEY (tenant_id, target_id)
        REFERENCES execution_targets (tenant_id, id) ON DELETE CASCADE,
    ADD CONSTRAINT lifecycle_policies_instance_class_fk FOREIGN KEY (tenant_id, instance_class_id)
        REFERENCES instance_classes (tenant_id, id) ON DELETE CASCADE,
    ADD CONSTRAINT lifecycle_policies_instance_fk FOREIGN KEY (tenant_id, instance_id)
        REFERENCES agent_instances (tenant_id, id) ON DELETE CASCADE;

CREATE INDEX lifecycle_policies_project ON lifecycle_policies (tenant_id, project_id) WHERE project_id IS NOT NULL;
CREATE INDEX lifecycle_policies_target ON lifecycle_policies (tenant_id, target_id) WHERE target_id IS NOT NULL;
CREATE INDEX lifecycle_policies_instance_class ON lifecycle_policies (tenant_id, instance_class_id) WHERE instance_class_id IS NOT NULL;
CREATE INDEX lifecycle_policies_instance ON lifecycle_policies (tenant_id, instance_id) WHERE instance_id IS NOT NULL;

-- +goose Down
-- 已经无主的策略不会在回滚时复活；保留所有仍有效的策略及旧版本字段。
ALTER TABLE lifecycle_policies
    DROP COLUMN instance_id,
    DROP COLUMN instance_class_id,
    DROP COLUMN target_id,
    DROP COLUMN project_id;
DROP INDEX agent_instances_tenant_id_id;
DROP INDEX instance_classes_tenant_id_id;
DROP INDEX execution_targets_tenant_id_id;
DROP INDEX projects_tenant_id_id;
