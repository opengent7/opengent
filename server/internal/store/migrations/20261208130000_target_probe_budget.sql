-- +goose Up
-- 多副本共享的机器接入探测配额与并发租约：按租户限制沙箱/K8s 探测频率与并发数，防止多副本放大配额。
CREATE TABLE target_probe_buckets (
    tenant_id    text PRIMARY KEY REFERENCES tenants (id) ON DELETE CASCADE,
    window_start timestamptz NOT NULL,
    used_count   integer NOT NULL CHECK (used_count >= 0),
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE target_probe_buckets ENABLE ROW LEVEL SECURITY;
ALTER TABLE target_probe_buckets FORCE ROW LEVEL SECURITY;
CREATE POLICY target_probe_buckets_scope ON target_probe_buckets
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON target_probe_buckets TO opengent_app;

CREATE TABLE target_probe_leases (
    id         text PRIMARY KEY,
    tenant_id  text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX target_probe_leases_tenant_expires_idx ON target_probe_leases (tenant_id, expires_at);
ALTER TABLE target_probe_leases ENABLE ROW LEVEL SECURITY;
ALTER TABLE target_probe_leases FORCE ROW LEVEL SECURITY;
CREATE POLICY target_probe_leases_scope ON target_probe_leases
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON target_probe_leases TO opengent_app;

-- +goose Down
DROP TABLE target_probe_leases;
DROP TABLE target_probe_buckets;
