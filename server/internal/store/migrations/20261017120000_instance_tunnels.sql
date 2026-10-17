-- +goose Up
-- 实例主动隧道（需求文档 §8.8.3；M2 U3）。每次启动实例时签发一次性引导令牌（只保存哈希，短时效、单次使用），Runtime
-- Agent 用它换取只对本实例有效的证书；agent_instances.tunnel_cert_serial 记录最近一次签发的证书序列号，只有它能连接
-- Tunnel Hub（重新签发即吊销旧证书；实例删除后拒绝连接）。
CREATE TABLE instance_tunnel_tokens (
    id          text PRIMARY KEY,
    tenant_id   text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    instance_id text NOT NULL REFERENCES agent_instances (id),
    token_hash  text NOT NULL UNIQUE,
    expires_at  timestamptz NOT NULL,
    used_at     timestamptz,
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX instance_tunnel_tokens_tenant_instance ON instance_tunnel_tokens (tenant_id, instance_id);
CREATE INDEX instance_tunnel_tokens_instance_id ON instance_tunnel_tokens (instance_id);

ALTER TABLE instance_tunnel_tokens ENABLE ROW LEVEL SECURITY;
ALTER TABLE instance_tunnel_tokens FORCE ROW LEVEL SECURITY;
CREATE POLICY instance_tunnel_tokens_scope ON instance_tunnel_tokens
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

ALTER TABLE agent_instances ADD COLUMN tunnel_cert_serial text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE agent_instances DROP COLUMN tunnel_cert_serial;
DROP TABLE instance_tunnel_tokens;
