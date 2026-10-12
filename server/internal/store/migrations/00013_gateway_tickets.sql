-- +goose Up
-- Gateway 一次性票据（M1a 任务 C3，需求文档 §7.3）：WebSocket 升级等无法携带请求头的场景用 og_ticket 证明平台身份。
-- 60 秒有效、只能使用一次、绑定实例与签发时的登录会话；只保存哈希。

CREATE TABLE gateway_tickets (
    id          text PRIMARY KEY,
    tenant_id   text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    instance_id text NOT NULL REFERENCES agent_instances (id) ON DELETE CASCADE,
    user_id     text NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    -- 签发时的登录会话（auth_sessions.family_id）；会话被吊销后票据随之失效。
    session_id  text NOT NULL,
    token_hash  text NOT NULL UNIQUE,
    expires_at  timestamptz NOT NULL,
    used_at     timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX gateway_tickets_tenant_expires ON gateway_tickets (tenant_id, expires_at);
CREATE INDEX gateway_tickets_instance_id ON gateway_tickets (instance_id);
CREATE INDEX gateway_tickets_user_id ON gateway_tickets (user_id);

ALTER TABLE gateway_tickets ENABLE ROW LEVEL SECURITY;
ALTER TABLE gateway_tickets FORCE ROW LEVEL SECURITY;
CREATE POLICY gateway_tickets_scope ON gateway_tickets USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE gateway_tickets;
