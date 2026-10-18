-- +goose Up
-- E2B 协议的沙箱目标（M2 U7）：sandbox_url 是沙箱流量入口（自托管时为平台的 client-proxy；为空时按平台约定推导）；
-- sandbox_templates 记录目标上由 Runtime 镜像构建的模板（E2B 的 CPU 与内存由模板决定，按"镜像 × 规格"命名）与构建状态，
-- 只用于展示，模板是否可用以平台为准。
ALTER TABLE target_sandbox_configs ADD COLUMN sandbox_url text NOT NULL DEFAULT '';

CREATE TABLE sandbox_templates (
    target_id  text NOT NULL REFERENCES execution_targets (id) ON DELETE CASCADE,
    tenant_id  text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    name       text NOT NULL,
    image      text NOT NULL,
    cpu_count  integer NOT NULL,
    memory_mb  integer NOT NULL,
    status     text NOT NULL CHECK (status IN ('building', 'ready', 'failed')),
    error      text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (target_id, name)
);
CREATE INDEX sandbox_templates_tenant ON sandbox_templates (tenant_id, target_id);
ALTER TABLE sandbox_templates ENABLE ROW LEVEL SECURITY;
ALTER TABLE sandbox_templates FORCE ROW LEVEL SECURITY;
CREATE POLICY sandbox_templates_scope ON sandbox_templates USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE sandbox_templates;
ALTER TABLE target_sandbox_configs DROP COLUMN sandbox_url;
