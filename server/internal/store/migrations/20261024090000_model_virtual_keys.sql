-- +goose Up
-- 模型网关虚拟 Key（P1，docs/design/plan-model-gateway-plugins.md §5.3、§11 第 9 项）：实例之外的调用方（桌面端本地模式、脚本、
-- 服务账号）以 `ogvk.<id>.<secret>` 调用模型网关。ID 只用于定位、不是凭据；只保存完整令牌的 SHA-256（auth.HashToken），
-- 令牌原文只在签发 / 轮换的响应中出现一次。实例流量仍用实例证书，不签发虚拟 Key（D-077）。
--
-- 归属：租户 + 成员（或服务账号，D-066）+ 项目，可选绑定一个实例（实例必须仍存在、属于该成员与项目，否则拒绝）。可选限制
-- 路由组（route_group_ids）与模型名模式（model_patterns，path.Match 语法）；空数组表示不限制。必须有过期时间。
-- 每次请求都在租户作用域内重读本行并校验过期、吊销、成员与项目状态（plan §5.3 第 2 段），不缓存认证结果。
CREATE TABLE model_virtual_keys (
    id              text PRIMARY KEY,
    tenant_id       text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    user_id         text NOT NULL,
    project_id      text NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    -- 不建外键：实例删除后 Key 不能因 SET NULL 变成不绑定实例的 Key；网关每次请求校验实例仍存在且未进入删除流程。
    instance_id     text,
    name            text NOT NULL DEFAULT '' CHECK (char_length(name) <= 100),
    route_group_ids text[] NOT NULL DEFAULT '{}',
    model_patterns  text[] NOT NULL DEFAULT '{}',
    -- 完整令牌的 SHA-256（十六进制）；last4 只用于界面辨认。
    secret_hash     text NOT NULL CHECK (secret_hash ~ '^[0-9a-f]{64}$'),
    last4           text NOT NULL CHECK (char_length(last4) = 4),
    expires_at      timestamptz NOT NULL,
    revoked_at      timestamptz,
    revoked_reason  text CHECK (revoked_reason IN (
        'owner', 'tenant_admin', 'project_member_removed', 'member_disabled', 'project_archived', 'scope_reduced')),
    revoked_by      text REFERENCES users (id) ON DELETE SET NULL,
    rotated_at      timestamptz,
    last_used_at    timestamptz,
    created_by      text REFERENCES users (id) ON DELETE SET NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    -- 成员移出租户（成员关系删除）时随之删除。
    FOREIGN KEY (tenant_id, user_id) REFERENCES memberships (tenant_id, user_id) ON DELETE CASCADE,
    CHECK ((revoked_at IS NULL) = (revoked_reason IS NULL)),
    CHECK (expires_at > created_at)
);
CREATE INDEX model_virtual_keys_tenant_created ON model_virtual_keys (tenant_id, created_at DESC, id DESC);
CREATE INDEX model_virtual_keys_tenant_user ON model_virtual_keys (tenant_id, user_id, created_at DESC, id DESC);
CREATE INDEX model_virtual_keys_tenant_project ON model_virtual_keys (tenant_id, project_id);
CREATE INDEX model_virtual_keys_project ON model_virtual_keys (project_id);
CREATE INDEX model_virtual_keys_revoked_by ON model_virtual_keys (revoked_by);
CREATE INDEX model_virtual_keys_created_by ON model_virtual_keys (created_by);
ALTER TABLE model_virtual_keys ENABLE ROW LEVEL SECURITY;
ALTER TABLE model_virtual_keys FORCE ROW LEVEL SECURITY;
CREATE POLICY model_virtual_keys_scope ON model_virtual_keys USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- 虚拟 Key 的事件（plan §5.3）：签发、轮换、吊销与认证被拒绝（ID 正确但 secret 错误、过期、已吊销、成员或项目不可用、
-- 策略关闭）。只有 Key ID、动作、主体与原因，不含令牌与哈希。只追加：应用账号没有 UPDATE / DELETE 权限。
CREATE TABLE model_virtual_key_events (
    id             text PRIMARY KEY,
    tenant_id      text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    virtual_key_id text NOT NULL,
    action         text NOT NULL CHECK (action IN ('issue', 'rotate', 'revoke', 'deny')),
    -- 为空表示系统（网关的拒绝事件）。
    actor_id       text,
    reason         text NOT NULL DEFAULT '' CHECK (char_length(reason) <= 64),
    created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX model_virtual_key_events_key ON model_virtual_key_events (tenant_id, virtual_key_id, created_at);
CREATE INDEX model_virtual_key_events_tenant_created ON model_virtual_key_events (tenant_id, created_at);
ALTER TABLE model_virtual_key_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE model_virtual_key_events FORCE ROW LEVEL SECURITY;
CREATE POLICY model_virtual_key_events_scope ON model_virtual_key_events
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
REVOKE UPDATE, DELETE ON model_virtual_key_events FROM opengent_app;

-- 账本：实例外的请求 caller_kind = virtual_key，virtual_key_id 指向 Key；没有绑定实例时 instance_id 为空字符串（列保持
-- NOT NULL，上一版本照常读取）。尝试记录同样记录 Key。
ALTER TABLE llm_attempts ADD COLUMN virtual_key_id text;

-- +goose Down
ALTER TABLE llm_attempts DROP COLUMN virtual_key_id;
DROP TABLE model_virtual_key_events;
DROP TABLE model_virtual_keys;
