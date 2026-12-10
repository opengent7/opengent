-- +goose Up
-- Wave 2C (D-133):
-- 1. MCP OAuth 令牌与 PKCE 状态表（凭据经 secret.Box 信封加密，FORCE RLS 按租户隔离）。
-- 2. Instructions 与 Subagents 一等能力表，并扩展 capability_assignments / instance_capabilities 的 capability_type 约束。

CREATE TABLE mcp_oauth_tokens (
    tenant_id         text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    mcp_server_id     text NOT NULL REFERENCES mcp_servers (id) ON DELETE CASCADE,
    user_id           text NOT NULL DEFAULT '',
    access_token_enc  bytea NOT NULL,
    refresh_token_enc bytea,
    token_type        text NOT NULL DEFAULT 'Bearer',
    scope             text NOT NULL DEFAULT '',
    expires_at        timestamptz,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, mcp_server_id, user_id)
);
CREATE INDEX mcp_oauth_tokens_server ON mcp_oauth_tokens (tenant_id, mcp_server_id);
ALTER TABLE mcp_oauth_tokens ENABLE ROW LEVEL SECURITY;
ALTER TABLE mcp_oauth_tokens FORCE ROW LEVEL SECURITY;
CREATE POLICY mcp_oauth_tokens_scope ON mcp_oauth_tokens
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON mcp_oauth_tokens TO opengent_app;

CREATE TABLE mcp_oauth_states (
    state             text PRIMARY KEY,
    tenant_id         text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    mcp_server_id     text NOT NULL REFERENCES mcp_servers (id) ON DELETE CASCADE,
    user_id           text NOT NULL,
    token_scope       text NOT NULL DEFAULT 'shared' CHECK (token_scope IN ('shared', 'per_user')),
    code_verifier_enc bytea NOT NULL,
    redirect_uri      text NOT NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    expires_at        timestamptz NOT NULL
);
CREATE INDEX mcp_oauth_states_expires ON mcp_oauth_states (expires_at);
ALTER TABLE mcp_oauth_states ENABLE ROW LEVEL SECURITY;
ALTER TABLE mcp_oauth_states FORCE ROW LEVEL SECURITY;
CREATE POLICY mcp_oauth_states_scope ON mcp_oauth_states
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON mcp_oauth_states TO opengent_app;

CREATE TABLE instructions (
    id                text PRIMARY KEY,
    tenant_id         text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    scope             text NOT NULL CHECK (scope IN ('tenant', 'project')),
    project_id        text NOT NULL DEFAULT '',
    name              text NOT NULL,
    description       text NOT NULL DEFAULT '',
    content           text NOT NULL,
    applicable_agents text[] NOT NULL DEFAULT '{}',
    status            text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    version           integer NOT NULL DEFAULT 1,
    created_by        text NOT NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, scope, project_id, name)
);
CREATE INDEX instructions_tenant_scope ON instructions (tenant_id, scope, project_id);
ALTER TABLE instructions ENABLE ROW LEVEL SECURITY;
ALTER TABLE instructions FORCE ROW LEVEL SECURITY;
CREATE POLICY instructions_scope ON instructions
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON instructions TO opengent_app;

CREATE TABLE subagents (
    id                text PRIMARY KEY,
    tenant_id         text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    scope             text NOT NULL CHECK (scope IN ('tenant', 'project')),
    project_id        text NOT NULL DEFAULT '',
    name              text NOT NULL,
    description       text NOT NULL DEFAULT '',
    model             text NOT NULL DEFAULT '',
    tools             text[] NOT NULL DEFAULT '{}',
    prompt            text NOT NULL,
    applicable_agents text[] NOT NULL DEFAULT '{}',
    status            text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    version           integer NOT NULL DEFAULT 1,
    created_by        text NOT NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, scope, project_id, name)
);
CREATE INDEX subagents_tenant_scope ON subagents (tenant_id, scope, project_id);
ALTER TABLE subagents ENABLE ROW LEVEL SECURITY;
ALTER TABLE subagents FORCE ROW LEVEL SECURITY;
CREATE POLICY subagents_scope ON subagents
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON subagents TO opengent_app;

ALTER TABLE capability_assignments
    DROP CONSTRAINT capability_assignments_capability_type_check,
    ADD CONSTRAINT capability_assignments_capability_type_check
        CHECK (capability_type IN ('skill', 'mcp', 'plugin', 'instruction', 'subagent'));

ALTER TABLE instance_capabilities
    DROP CONSTRAINT instance_capabilities_capability_type_check,
    ADD CONSTRAINT instance_capabilities_capability_type_check
        CHECK (capability_type IN ('skill', 'mcp', 'plugin', 'instruction', 'subagent'));

-- +goose Down
SELECT set_config('app.platform_scope', 'on', true);
DELETE FROM instance_capabilities WHERE capability_type IN ('instruction', 'subagent');
DELETE FROM capability_assignments WHERE capability_type IN ('instruction', 'subagent');
SELECT set_config('app.platform_scope', '', true);

ALTER TABLE instance_capabilities
    DROP CONSTRAINT instance_capabilities_capability_type_check,
    ADD CONSTRAINT instance_capabilities_capability_type_check
        CHECK (capability_type IN ('skill', 'mcp', 'plugin'));

ALTER TABLE capability_assignments
    DROP CONSTRAINT capability_assignments_capability_type_check,
    ADD CONSTRAINT capability_assignments_capability_type_check
        CHECK (capability_type IN ('skill', 'mcp', 'plugin'));

DROP TABLE subagents;
DROP TABLE instructions;
DROP TABLE mcp_oauth_states;
DROP TABLE mcp_oauth_tokens;
