-- +goose Up
-- 模型网关的数据模型（M6 L 阶段 1 第 2 步，docs/design/plan-model-gateway-plugins.md §5.1、§5.2、§5.5）：自有供应商配置与
-- 外部连接（同一类型可以有多条）、自有账户、模型目录、路由组及其有序成员与不可变发布版本。本迁移只建表，不接入请求路由。
-- 现有 model_providers（代换 / 直接注入，每种类型一条）保持不变。

-- 密钥用途（§5.1）：模型网关的上游账户凭据、外部连接的推理与管理凭据都保存为租户级 api_key 密钥，以 purpose 区分。
-- 非 general 的密钥由模型网关接口维护：密钥接口看不到它们，模型供应商、实例绑定与 Skill / MCP / 插件都不能选中它们。
ALTER TABLE secrets ADD COLUMN purpose text NOT NULL DEFAULT 'general'
    CHECK (purpose IN ('general', 'upstream_credential', 'backend_inference', 'backend_management'));
ALTER TABLE secrets ADD CONSTRAINT secrets_purpose_tenant_api_key
    CHECK (purpose = 'general' OR (type = 'api_key' AND scope = 'tenant'));

-- 自有供应商配置（provider_kind = native，plugin_key = opengent）或外部模型网关连接（external_connector）。
-- plugin_key 与 provider_kind 创建后不能修改；插件目录与租户启停（model_gateway_plugins）在后续 PR 引入，届时按 plugin_key 关联。
CREATE TABLE model_gateway_providers (
    id                   text PRIMARY KEY,
    tenant_id            text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    plugin_key           text NOT NULL CHECK (plugin_key IN ('opengent', 'cliproxyapi', 'new-api', 'sub2api')),
    plugin_version       text NOT NULL DEFAULT '',
    provider_kind        text NOT NULL CHECK (provider_kind IN ('native', 'external_connector')),
    name                 text NOT NULL,
    -- 自有类型的上游供应商与可选上游地址（为空表示官方地址）；凭据在账户中。
    upstream_provider    text NOT NULL DEFAULT ''
        CHECK (upstream_provider IN ('', 'anthropic', 'openai', 'gemini', 'openai_compatible')),
    upstream_base_url    text NOT NULL DEFAULT '',
    -- 外部类型：后端版本、推理连接（必填）与管理连接（可空）；两类凭据分开保存，不能互相借用。
    backend_version      text NOT NULL DEFAULT '',
    inference_base_url   text NOT NULL DEFAULT '',
    inference_secret_id  text REFERENCES secrets (id) ON DELETE RESTRICT,
    management_base_url  text NOT NULL DEFAULT '',
    management_secret_id text REFERENCES secrets (id) ON DELETE RESTRICT,
    external_scope_ref   text NOT NULL DEFAULT '',
    status               text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled')),
    -- 可用的项目；空表示全部项目。
    allowed_project_ids  text[] NOT NULL DEFAULT '{}',
    created_by           text REFERENCES users (id) ON DELETE SET NULL,
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, name),
    CHECK ((plugin_key = 'opengent') = (provider_kind = 'native')),
    CHECK (provider_kind <> 'native' OR (
        upstream_provider <> '' AND backend_version = '' AND inference_base_url = '' AND inference_secret_id IS NULL
        AND management_base_url = '' AND management_secret_id IS NULL AND external_scope_ref = '')),
    CHECK (provider_kind <> 'external_connector' OR (
        upstream_provider = '' AND upstream_base_url = '' AND inference_base_url <> '' AND inference_secret_id IS NOT NULL)),
    CHECK ((management_base_url = '') = (management_secret_id IS NULL)),
    CHECK (inference_secret_id IS NULL OR management_secret_id IS NULL OR inference_secret_id <> management_secret_id)
);
CREATE INDEX model_gateway_providers_tenant_created ON model_gateway_providers (tenant_id, created_at, id);
CREATE INDEX model_gateway_providers_inference_secret ON model_gateway_providers (inference_secret_id);
CREATE INDEX model_gateway_providers_management_secret ON model_gateway_providers (management_secret_id);
CREATE INDEX model_gateway_providers_created_by ON model_gateway_providers (created_by);
ALTER TABLE model_gateway_providers ENABLE ROW LEVEL SECURITY;
ALTER TABLE model_gateway_providers FORCE ROW LEVEL SECURITY;
CREATE POLICY model_gateway_providers_scope ON model_gateway_providers
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- 账户：自有类型引用 upstream_credential 密钥；外部类型只是外部账户的投影（external_account_ref），不导入外部凭据。
CREATE TABLE model_gateway_accounts (
    id                   text PRIMARY KEY,
    tenant_id            text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    provider_id          text NOT NULL,
    secret_id            text REFERENCES secrets (id) ON DELETE RESTRICT,
    external_account_ref text NOT NULL DEFAULT '',
    account_label        text NOT NULL,
    auth_kind            text NOT NULL CHECK (auth_kind IN ('api_key', 'oauth_subscription', 'device_code', 'service_token')),
    status               text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'disabled', 'pending_authorization', 'error')),
    observed_at          timestamptz,
    quota_snapshot       jsonb,
    created_by           text REFERENCES users (id) ON DELETE SET NULL,
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, provider_id) REFERENCES model_gateway_providers (tenant_id, id) ON DELETE CASCADE,
    UNIQUE (tenant_id, provider_id, account_label),
    CHECK (secret_id IS NULL OR external_account_ref = ''),
    CHECK (auth_kind <> 'api_key' OR secret_id IS NOT NULL OR external_account_ref <> '')
);
CREATE INDEX model_gateway_accounts_tenant_provider_created ON model_gateway_accounts (tenant_id, provider_id, created_at, id);
CREATE INDEX model_gateway_accounts_secret ON model_gateway_accounts (secret_id);
CREATE INDEX model_gateway_accounts_created_by ON model_gateway_accounts (created_by);
ALTER TABLE model_gateway_accounts ENABLE ROW LEVEL SECURITY;
ALTER TABLE model_gateway_accounts FORCE ROW LEVEL SECURITY;
CREATE POLICY model_gateway_accounts_scope ON model_gateway_accounts
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- 模型目录：管理员发布的后端模型（手动登记或发现后确认）。model_slug 是对外模型名，不同连接可以发布同一个 slug；
-- price_snapshot 在阶段 3 使用。
CREATE TABLE model_catalog_entries (
    id                text PRIMARY KEY,
    tenant_id         text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    provider_id       text NOT NULL,
    backend_model     text NOT NULL,
    backend_route_ref text NOT NULL DEFAULT '',
    model_slug        text NOT NULL,
    display_name      text NOT NULL DEFAULT '',
    protocols         text[] NOT NULL
        CHECK (cardinality(protocols) > 0 AND protocols <@ ARRAY['anthropic', 'chat', 'responses']::text[]),
    context_tokens    integer CHECK (context_tokens IS NULL OR context_tokens > 0),
    price_snapshot    jsonb,
    source            text NOT NULL DEFAULT 'manual' CHECK (source IN ('manual', 'discovered')),
    enabled           boolean NOT NULL DEFAULT true,
    created_by        text REFERENCES users (id) ON DELETE SET NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, provider_id) REFERENCES model_gateway_providers (tenant_id, id) ON DELETE CASCADE,
    UNIQUE (tenant_id, provider_id, backend_model, backend_route_ref)
);
CREATE INDEX model_catalog_entries_tenant_provider_created ON model_catalog_entries (tenant_id, provider_id, created_at, id);
CREATE INDEX model_catalog_entries_tenant_slug ON model_catalog_entries (tenant_id, model_slug);
CREATE INDEX model_catalog_entries_created_by ON model_catalog_entries (created_by);
ALTER TABLE model_catalog_entries ENABLE ROW LEVEL SECURITY;
ALTER TABLE model_catalog_entries FORCE ROW LEVEL SECURITY;
CREATE POLICY model_catalog_entries_scope ON model_catalog_entries
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- 路由组：可编辑的草稿（策略、有序成员）与发布指针。draft_version 每次修改与发布时递增，发布按预期版本校验（409）。
-- 执行路径只读发布指针指向的不可变版本，不读草稿。
CREATE TABLE model_route_groups (
    id                    text PRIMARY KEY,
    tenant_id             text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    name                  text NOT NULL,
    model_slug            text NOT NULL,
    description           text NOT NULL DEFAULT '',
    strategy              text NOT NULL DEFAULT 'order' CHECK (strategy IN ('order')),
    status                text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'published', 'disabled')),
    draft_version         bigint NOT NULL DEFAULT 1 CHECK (draft_version > 0),
    published_revision_id text,
    published_at          timestamptz,
    -- 可用的项目；空表示全部项目（成员级绑定在后续 PR）。
    allowed_project_ids   text[] NOT NULL DEFAULT '{}',
    created_by            text REFERENCES users (id) ON DELETE SET NULL,
    created_at            timestamptz NOT NULL DEFAULT now(),
    updated_at            timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, name),
    UNIQUE (tenant_id, model_slug),
    CHECK (status <> 'published' OR published_revision_id IS NOT NULL),
    CHECK ((published_revision_id IS NULL) = (published_at IS NULL))
);
CREATE INDEX model_route_groups_tenant_created ON model_route_groups (tenant_id, created_at, id);
CREATE INDEX model_route_groups_created_by ON model_route_groups (created_by);
ALTER TABLE model_route_groups ENABLE ROW LEVEL SECURITY;
ALTER TABLE model_route_groups FORCE ROW LEVEL SECURITY;
CREATE POLICY model_route_groups_scope ON model_route_groups USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- 草稿成员：priority 越小越先尝试（order 策略）。引用的连接被成员使用时不能删除。
CREATE TABLE model_route_members (
    id                text PRIMARY KEY,
    tenant_id         text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    route_group_id    text NOT NULL,
    provider_id       text NOT NULL,
    backend_model     text NOT NULL,
    backend_route_ref text NOT NULL DEFAULT '',
    protocol          text NOT NULL CHECK (protocol IN ('anthropic', 'chat', 'responses')),
    priority          integer NOT NULL CHECK (priority >= 0),
    weight            integer NOT NULL DEFAULT 1 CHECK (weight BETWEEN 1 AND 1000),
    constraints       jsonb NOT NULL DEFAULT '{}',
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, route_group_id) REFERENCES model_route_groups (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, provider_id) REFERENCES model_gateway_providers (tenant_id, id) ON DELETE RESTRICT,
    UNIQUE (tenant_id, route_group_id, priority)
);
CREATE INDEX model_route_members_tenant_provider ON model_route_members (tenant_id, provider_id);
ALTER TABLE model_route_members ENABLE ROW LEVEL SECURITY;
ALTER TABLE model_route_members FORCE ROW LEVEL SECURITY;
CREATE POLICY model_route_members_scope ON model_route_members USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- 发布版本：发布时在同一事务内写入完整的策略与成员快照（不含凭据），再切换发布指针。内容不可修改。
CREATE TABLE model_route_revisions (
    id                text PRIMARY KEY,
    tenant_id         text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    route_group_id    text NOT NULL,
    revision_no       integer NOT NULL CHECK (revision_no > 0),
    strategy_snapshot jsonb NOT NULL,
    members_snapshot  jsonb NOT NULL CHECK (jsonb_typeof(members_snapshot) = 'array'),
    published_by      text REFERENCES users (id) ON DELETE SET NULL,
    published_at      timestamptz NOT NULL,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, route_group_id) REFERENCES model_route_groups (tenant_id, id) ON DELETE CASCADE,
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, route_group_id, revision_no)
);
CREATE INDEX model_route_revisions_published_by ON model_route_revisions (published_by);
ALTER TABLE model_route_revisions ENABLE ROW LEVEL SECURITY;
ALTER TABLE model_route_revisions FORCE ROW LEVEL SECURITY;
CREATE POLICY model_route_revisions_scope ON model_route_revisions USING (app_platform_scope() OR tenant_id = app_tenant_id());
REVOKE UPDATE ON model_route_revisions FROM opengent_app;

ALTER TABLE model_route_groups ADD CONSTRAINT model_route_groups_published_revision
    FOREIGN KEY (tenant_id, published_revision_id) REFERENCES model_route_revisions (tenant_id, id);
CREATE INDEX model_route_groups_published_revision ON model_route_groups (tenant_id, published_revision_id);

-- +goose Down
ALTER TABLE model_route_groups DROP CONSTRAINT model_route_groups_published_revision;
DROP TABLE model_route_revisions;
DROP TABLE model_route_members;
DROP TABLE model_route_groups;
DROP TABLE model_catalog_entries;
DROP TABLE model_gateway_accounts;
DROP TABLE model_gateway_providers;
-- 模型网关的密钥只能经模型网关使用；回退前先删除，避免回退后以普通 api_key 密钥出现在密钥列表中。
SELECT set_config('app.platform_scope', 'on', true);
DELETE FROM secrets WHERE purpose <> 'general';
ALTER TABLE secrets DROP CONSTRAINT secrets_purpose_tenant_api_key;
ALTER TABLE secrets DROP COLUMN purpose;
