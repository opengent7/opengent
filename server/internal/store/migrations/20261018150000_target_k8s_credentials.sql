-- +goose Up
-- K8s 目标的接入方式（需求文档 §8.3.1；M2 B1）：agent 为模式 A（Operator 经出站隧道接入，注册令牌），api 为模式 B（平台以
-- 受限 ServiceAccount 直连 API Server）。同一个集群只能选择一种方式；只有 kubernetes 目标可以是 api。
ALTER TABLE execution_targets ADD COLUMN access_mode text NOT NULL DEFAULT 'agent'
    CHECK (access_mode IN ('agent', 'api'));
ALTER TABLE execution_targets ADD CONSTRAINT execution_targets_api_mode_kubernetes CHECK (access_mode = 'agent' OR type = 'kubernetes');

-- 模式 B 的集群凭据：kubeconfig 或 API Server + CA + Token，整体以主密钥信封加密，只写不读；只保存可以展示的 API Server 地址
-- 与 Token 末 4 位，以及最近一次校验的结果（连通性、版本、缺少的权限、StorageClass 与 RuntimeClass）。
CREATE TABLE target_k8s_credentials (
    target_id      text PRIMARY KEY REFERENCES execution_targets (id) ON DELETE CASCADE,
    tenant_id      text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    kind           text NOT NULL CHECK (kind IN ('kubeconfig', 'token')),
    api_server     text NOT NULL,
    token_last4    text NOT NULL,
    insecure       boolean NOT NULL DEFAULT false,
    credential_enc bytea NOT NULL,
    check_result   jsonb NOT NULL DEFAULT '{}',
    checked_at     timestamptz,
    created_by     text REFERENCES users (id) ON DELETE SET NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX target_k8s_credentials_tenant ON target_k8s_credentials (tenant_id);
CREATE INDEX target_k8s_credentials_created_by ON target_k8s_credentials (created_by);
ALTER TABLE target_k8s_credentials ENABLE ROW LEVEL SECURITY;
ALTER TABLE target_k8s_credentials FORCE ROW LEVEL SECURITY;
CREATE POLICY target_k8s_credentials_scope ON target_k8s_credentials USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE target_k8s_credentials;
ALTER TABLE execution_targets DROP CONSTRAINT execution_targets_api_mode_kubernetes;
ALTER TABLE execution_targets DROP COLUMN access_mode;
