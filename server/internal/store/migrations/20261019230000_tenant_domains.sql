-- +goose Up
CREATE TABLE tenant_domains (
    id text PRIMARY KEY,
    tenant_id text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    domain text NOT NULL CHECK (domain = lower(domain)),
    verification_token text NOT NULL,
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'verified')),
    verified_at timestamptz,
    auto_join boolean NOT NULL DEFAULT false,
    require_sso boolean NOT NULL DEFAULT false,
    created_by text NOT NULL REFERENCES users (id),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((status = 'verified') = (verified_at IS NOT NULL)),
    CHECK (status = 'verified' OR (NOT auto_join AND NOT require_sso))
);
CREATE UNIQUE INDEX tenant_domains_tenant_domain ON tenant_domains (tenant_id, lower(domain));
CREATE UNIQUE INDEX tenant_domains_verified_domain ON tenant_domains (lower(domain)) WHERE status = 'verified';
CREATE INDEX tenant_domains_tenant_page ON tenant_domains (tenant_id, created_at, id);
CREATE INDEX tenant_domains_created_by ON tenant_domains (created_by);
ALTER TABLE tenant_domains ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenant_domains FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_domains_scope ON tenant_domains
    USING (app_platform_scope() OR tenant_id = app_tenant_id())
    WITH CHECK (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE tenant_domains;
