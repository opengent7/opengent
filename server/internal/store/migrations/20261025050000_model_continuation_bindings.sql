-- +goose Up
-- 模型网关有状态 continuation 的绑定（docs/design/plan-model-gateway-plugins.md §4.4、§5.2，D-085）：OpenAI Responses 的回复被上游
-- 保存（store 缺省或为 true）时，Gateway 登记"这次回复由哪个连接 / 账户在哪个路由组发布版本下产生"；之后带 previous_response_id
-- 的请求只按绑定发往同一连接、账户与发布版本，不切换、不回退到最新版本，每次仍校验当前授权（撤销优先于旧快照）。
--
-- 只保存响应 ID 的哈希（response_hash，domain.ContinuationHash），不保存响应 ID 原文（它是读取上游已保存回复的句柄）与任何正文。
-- 绑定按调用方隔离：同一租户、项目、成员，以及同一实例（caller_kind = instance）或同一虚拟 Key（virtual_key）；其他调用方查不到。
-- 多个 Gateway 副本共用这张表。过期的行由控制面的用量清理任务删除（Gateway 查询时也按 expires_at 判断，清理只影响存储）。
-- 绑定不可修改（应用角色没有 UPDATE 权限）。删除路由组时级联删除其绑定；被绑定引用的发布版本不能单独删除（外键 NO ACTION）。
CREATE TABLE model_continuation_bindings (
    id              text PRIMARY KEY,
    tenant_id       text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    project_id      text NOT NULL,
    user_id         text NOT NULL,
    caller_kind     text NOT NULL CHECK (caller_kind IN ('instance', 'virtual_key')),
    instance_id     text,
    virtual_key_id  text,
    response_hash   text NOT NULL CHECK (response_hash ~ '^[0-9a-f]{64}$'),
    route_group_id  text NOT NULL,
    revision_id     text NOT NULL,
    -- member_index 是成员在发布版本快照（members_snapshot）中的序号；provider_id / account_id 是产生回复的连接与账户（外部连接为空串，
    -- 账户在外部后端，由后端保证账户粘滞）。
    member_index    integer NOT NULL CHECK (member_index >= 0),
    provider_id     text NOT NULL,
    account_id      text NOT NULL DEFAULT '',
    expires_at      timestamptz NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, response_hash),
    FOREIGN KEY (tenant_id, route_group_id) REFERENCES model_route_groups (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, revision_id) REFERENCES model_route_revisions (tenant_id, id),
    -- 成员移出租户时随之删除。
    FOREIGN KEY (tenant_id, user_id) REFERENCES memberships (tenant_id, user_id) ON DELETE CASCADE,
    CHECK ((caller_kind = 'instance' AND instance_id IS NOT NULL AND virtual_key_id IS NULL)
        OR (caller_kind = 'virtual_key' AND virtual_key_id IS NOT NULL)),
    CHECK (expires_at > created_at)
);
CREATE INDEX model_continuation_bindings_group ON model_continuation_bindings (tenant_id, route_group_id);
CREATE INDEX model_continuation_bindings_revision ON model_continuation_bindings (tenant_id, revision_id);
CREATE INDEX model_continuation_bindings_provider ON model_continuation_bindings (tenant_id, provider_id);
CREATE INDEX model_continuation_bindings_user ON model_continuation_bindings (tenant_id, user_id);
CREATE INDEX model_continuation_bindings_expires ON model_continuation_bindings (tenant_id, expires_at);
ALTER TABLE model_continuation_bindings ENABLE ROW LEVEL SECURITY;
ALTER TABLE model_continuation_bindings FORCE ROW LEVEL SECURITY;
CREATE POLICY model_continuation_bindings_scope ON model_continuation_bindings
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
REVOKE UPDATE ON model_continuation_bindings FROM opengent_app;

-- 账本：尝试是否是继续上游已保存回复的请求（continuation 时 revision_id 是绑定的发布版本，不是当前发布版本）。
ALTER TABLE llm_attempts ADD COLUMN continuation boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE llm_attempts DROP COLUMN continuation;
DROP TABLE model_continuation_bindings;
