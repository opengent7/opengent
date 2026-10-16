-- +goose Up
-- 用户作用域需要为 /me 跨租户读取自己的租户与成员关系，但不能借此修改这些行。
-- 写入只允许显式的平台作用域或与当前租户匹配的租户作用域。
DROP POLICY tenants_scope ON tenants;
CREATE POLICY tenants_select_scope ON tenants FOR SELECT
    USING (app_platform_scope() OR id = app_tenant_id()
           OR EXISTS (SELECT 1 FROM memberships m WHERE m.tenant_id = tenants.id AND m.user_id = app_user_id()));
CREATE POLICY tenants_insert_scope ON tenants FOR INSERT
    WITH CHECK (app_platform_scope() OR id = app_tenant_id());
CREATE POLICY tenants_update_scope ON tenants FOR UPDATE
    USING (app_platform_scope() OR id = app_tenant_id())
    WITH CHECK (app_platform_scope() OR id = app_tenant_id());
CREATE POLICY tenants_delete_scope ON tenants FOR DELETE
    USING (app_platform_scope() OR id = app_tenant_id());

DROP POLICY memberships_scope ON memberships;
CREATE POLICY memberships_select_scope ON memberships FOR SELECT
    USING (app_platform_scope() OR tenant_id = app_tenant_id() OR user_id = app_user_id());
CREATE POLICY memberships_insert_scope ON memberships FOR INSERT
    WITH CHECK (app_platform_scope() OR tenant_id = app_tenant_id());
CREATE POLICY memberships_update_scope ON memberships FOR UPDATE
    USING (app_platform_scope() OR tenant_id = app_tenant_id())
    WITH CHECK (app_platform_scope() OR tenant_id = app_tenant_id());
CREATE POLICY memberships_delete_scope ON memberships FOR DELETE
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

CREATE TABLE oidc_identities (
    tenant_id text NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    issuer text NOT NULL,
    subject text NOT NULL,
    user_id text NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, issuer, subject)
);
CREATE INDEX oidc_identities_user ON oidc_identities(user_id);
ALTER TABLE oidc_identities ENABLE ROW LEVEL SECURITY;
ALTER TABLE oidc_identities FORCE ROW LEVEL SECURITY;
CREATE POLICY oidc_identities_scope ON oidc_identities
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

CREATE TABLE oidc_email_verifications (
    token_hash text PRIMARY KEY,
    tenant_id text NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    issuer text NOT NULL,
    subject text NOT NULL,
    email text NOT NULL,
    name text NOT NULL,
    groups jsonb NOT NULL,
    expires_at timestamptz NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX oidc_email_verifications_tenant ON oidc_email_verifications(tenant_id);
CREATE INDEX oidc_email_verifications_expiry ON oidc_email_verifications(expires_at);
ALTER TABLE oidc_email_verifications ENABLE ROW LEVEL SECURITY;
ALTER TABLE oidc_email_verifications FORCE ROW LEVEL SECURITY;
CREATE POLICY oidc_email_verifications_scope ON oidc_email_verifications
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

ALTER TABLE oidc_login_states ENABLE ROW LEVEL SECURITY;
ALTER TABLE oidc_login_states FORCE ROW LEVEL SECURITY;
CREATE POLICY oidc_login_states_scope ON oidc_login_states
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
ALTER TABLE notifications ADD COLUMN updated_at timestamptz NOT NULL DEFAULT now();
ALTER TABLE usage_rollup_state ADD COLUMN created_at timestamptz NOT NULL DEFAULT now();

-- +goose Down
ALTER TABLE usage_rollup_state DROP COLUMN created_at;
ALTER TABLE notifications DROP COLUMN updated_at;
DROP POLICY oidc_login_states_scope ON oidc_login_states;
ALTER TABLE oidc_login_states NO FORCE ROW LEVEL SECURITY;
ALTER TABLE oidc_login_states DISABLE ROW LEVEL SECURITY;
DROP TABLE oidc_email_verifications;
DROP TABLE oidc_identities;
DROP POLICY memberships_delete_scope ON memberships;
DROP POLICY memberships_update_scope ON memberships;
DROP POLICY memberships_insert_scope ON memberships;
DROP POLICY memberships_select_scope ON memberships;
CREATE POLICY memberships_scope ON memberships
    USING (app_platform_scope() OR tenant_id = app_tenant_id() OR user_id = app_user_id());
DROP POLICY tenants_delete_scope ON tenants;
DROP POLICY tenants_update_scope ON tenants;
DROP POLICY tenants_insert_scope ON tenants;
DROP POLICY tenants_select_scope ON tenants;
CREATE POLICY tenants_scope ON tenants
    USING (app_platform_scope() OR id = app_tenant_id()
           OR EXISTS (SELECT 1 FROM memberships m WHERE m.tenant_id = tenants.id AND m.user_id = app_user_id()));
