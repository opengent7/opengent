-- +goose Up
-- 租户级 OIDC（M1a 任务 A6，需求文档 §6.8.3）。P0 每个租户一个身份提供方。

CREATE TABLE tenant_sso_providers (
    id                  text PRIMARY KEY,
    tenant_id           text NOT NULL UNIQUE REFERENCES tenants (id) ON DELETE CASCADE,
    issuer              text NOT NULL,
    client_id           text NOT NULL,
    -- 信封加密的 Client Secret（internal/secret），API 只写不读，只返回末 4 位。
    client_secret_enc   bytea NOT NULL,
    client_secret_last4 text NOT NULL DEFAULT '',
    groups_claim        text NOT NULL DEFAULT 'groups',
    -- [{"group": "…", "role": "tenant_admin|member|auditor"}]，按顺序取第一条匹配。
    role_mappings       jsonb NOT NULL DEFAULT '[]',
    -- 没有任何映射匹配时授予的角色；为空表示拒绝登录。
    default_role        text CHECK (default_role IN ('tenant_admin', 'member', 'auditor')),
    enabled             boolean NOT NULL DEFAULT true,
    created_at          timestamptz NOT NULL DEFAULT now(),
    updated_at          timestamptz NOT NULL DEFAULT now()
);
ALTER TABLE tenant_sso_providers ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenant_sso_providers FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_sso_providers_scope ON tenant_sso_providers
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- OIDC 登录过程中的一次性状态（10 分钟有效，使用后删除）。属于认证流程的临时数据（与 auth_sessions 同类），
-- 登录开始时尚无用户与租户作用域，因此不启用 RLS；只能经 state 的哈希查到。
CREATE TABLE oidc_login_states (
    state_hash    text PRIMARY KEY,
    tenant_id     text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    code_verifier text NOT NULL,
    nonce         text NOT NULL,
    return_to     text NOT NULL DEFAULT '/',
    expires_at    timestamptz NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX oidc_login_states_tenant_id ON oidc_login_states (tenant_id);
CREATE INDEX oidc_login_states_expires_at ON oidc_login_states (expires_at);

-- +goose Down
DROP TABLE oidc_login_states;
DROP TABLE tenant_sso_providers;
