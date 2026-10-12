-- +goose Up
-- 生命周期策略（M1b G2，需求文档 §5.3.6、§10.2.7）：租户、项目、执行目标、实例规格、实例五个层级各至多一份，
-- 与平台默认值按层级合并（domain.MergeLifecycle）。bounded 为 true 表示由项目管理员设置，数值不能超过上一层的生效值。
CREATE TABLE lifecycle_policies (
    id         text PRIMARY KEY,
    tenant_id  text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    level      text NOT NULL CHECK (level IN ('tenant', 'project', 'target', 'instance_class', 'instance')),
    scope_id   text NOT NULL,
    settings   jsonb NOT NULL DEFAULT '{}',
    bounded    boolean NOT NULL DEFAULT false,
    updated_by text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, level, scope_id)
);

ALTER TABLE lifecycle_policies ENABLE ROW LEVEL SECURITY;
ALTER TABLE lifecycle_policies FORCE ROW LEVEL SECURITY;
CREATE POLICY lifecycle_policies_scope ON lifecycle_policies USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE lifecycle_policies;
