-- +goose Up
-- 多副本共享的能力探测与 Git 导入限流窗口：按 (tenant_id, bucket) 独立计数，
-- 避免 Skill 探测/导入、MCP 连通性测试与模型网关探测互相抢占配额。
CREATE TABLE capability_probe_buckets (
    tenant_id    text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    bucket       text NOT NULL CHECK (bucket <> ''),
    window_start timestamptz NOT NULL,
    used_count   integer NOT NULL CHECK (used_count >= 0),
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, bucket)
);
ALTER TABLE capability_probe_buckets ENABLE ROW LEVEL SECURITY;
ALTER TABLE capability_probe_buckets FORCE ROW LEVEL SECURITY;
CREATE POLICY capability_probe_buckets_scope ON capability_probe_buckets
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON capability_probe_buckets TO opengent_app;

-- +goose Down
DROP TABLE capability_probe_buckets;
