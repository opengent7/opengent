-- +goose Up
-- 托管轮换推理 Key（plan-model-gateway-plugins.md §6.1.1、§9 阶段 2 第 6.7 项，PR E.7；产品决定见 用户待确认下.md 第 159、164 项）：
--
-- 1. model_gateway_operations：外部连接的异步管理操作（202 + 操作，River 任务推进）。现有的 operations 表绑定实例（instance_id 必填），
--    所以单独建表；同一连接同时只有一个进行中的操作。error_code 只有分类（不含后端正文），warnings 是稳定的警告代码。
-- 2. model_gateway_managed_refs：OpenGent 在外部后端上托管的对象（kind = backend_token：推理 Key）。轮换只写入、删除这里登记过的对象：
--    origin = adopted 是第一次轮换时登记的、连接原有的推理 Key，issued 是 OpenGent 新建的（名称 opengent-<连接>-<序号>）。external_id
--    是后端的对象 ID（New API 令牌 ID），key_hash 是 Key 的加盐摘要（CLIProxyAPI 的 access.api-keys 只有 Key 本身）；Key 明文只在 Secret
--    Box（连接的推理密钥）中。状态：creating（已登记、后端可能已新建）、active（连接正在使用）、revoking（已被继任、等待删除）、revoked、
--    failed（新建失败且已清理）、cleanup_pending（删除失败，下次轮换重试）、detached（不再是连接的 Key，但不是 OpenGent 删除的）。
-- 3. model_gateway_providers.management_grants：级别探测另外确认的凭据权限（目前只有 tokens.issue：New API PAT 有 api_key:reveal）。
--
-- 连接删除时两张表的行级联删除；后端上的对象不随之删除（不在删除连接时写后端）。
ALTER TABLE model_gateway_providers
    ADD COLUMN management_grants text[] NOT NULL DEFAULT '{}' CHECK (management_grants <@ ARRAY['tokens.issue']::text[]);

CREATE TABLE model_gateway_operations (
    id           text PRIMARY KEY,
    tenant_id    text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    provider_id  text NOT NULL,
    type         text NOT NULL CHECK (type IN ('rotate_inference_key')),
    status       text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'running', 'succeeded', 'failed')),
    phase        text NOT NULL DEFAULT '' CHECK (phase IN ('', 'rotating', 'done')),
    error_code   text NOT NULL DEFAULT '' CHECK (error_code ~ '^[a-z_]{0,64}$'),
    warnings     text[] NOT NULL DEFAULT '{}',
    requested_by text REFERENCES users (id) ON DELETE SET NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    started_at   timestamptz,
    finished_at  timestamptz,
    updated_at   timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, provider_id) REFERENCES model_gateway_providers (tenant_id, id) ON DELETE CASCADE,
    CHECK ((status IN ('succeeded', 'failed')) = (finished_at IS NOT NULL))
);
CREATE UNIQUE INDEX model_gateway_operations_one_active ON model_gateway_operations (tenant_id, provider_id) WHERE status IN ('pending', 'running');
CREATE INDEX model_gateway_operations_tenant_provider ON model_gateway_operations (tenant_id, provider_id, created_at DESC, id DESC);
CREATE INDEX model_gateway_operations_requested_by ON model_gateway_operations (requested_by);
ALTER TABLE model_gateway_operations ENABLE ROW LEVEL SECURITY;
ALTER TABLE model_gateway_operations FORCE ROW LEVEL SECURITY;
CREATE POLICY model_gateway_operations_scope ON model_gateway_operations
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

CREATE TABLE model_gateway_managed_refs (
    id           text PRIMARY KEY,
    tenant_id    text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    provider_id  text NOT NULL,
    kind         text NOT NULL CHECK (kind IN ('backend_token')),
    seq          integer NOT NULL CHECK (seq >= 1),
    origin       text NOT NULL CHECK (origin IN ('adopted', 'issued')),
    name         text NOT NULL DEFAULT '' CHECK (length(name) <= 128),
    external_id  text NOT NULL DEFAULT '' CHECK (external_id ~ '^[0-9]{0,19}$'),
    key_hash     text NOT NULL DEFAULT '' CHECK (key_hash ~ '^([0-9a-f]{64})?$'),
    status       text NOT NULL CHECK (status IN ('creating', 'active', 'revoking', 'revoked', 'failed', 'cleanup_pending', 'detached')),
    operation_id text NOT NULL REFERENCES model_gateway_operations (id) ON DELETE CASCADE,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (tenant_id, provider_id) REFERENCES model_gateway_providers (tenant_id, id) ON DELETE CASCADE,
    UNIQUE (tenant_id, provider_id, kind, seq)
);
-- 一个连接同时只有一个正在使用的托管 Key。
CREATE UNIQUE INDEX model_gateway_managed_refs_one_active ON model_gateway_managed_refs (tenant_id, provider_id, kind) WHERE status = 'active';
CREATE INDEX model_gateway_managed_refs_operation ON model_gateway_managed_refs (operation_id);
ALTER TABLE model_gateway_managed_refs ENABLE ROW LEVEL SECURITY;
ALTER TABLE model_gateway_managed_refs FORCE ROW LEVEL SECURITY;
CREATE POLICY model_gateway_managed_refs_scope ON model_gateway_managed_refs
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE model_gateway_managed_refs;
DROP TABLE model_gateway_operations;
ALTER TABLE model_gateway_providers DROP COLUMN management_grants;
