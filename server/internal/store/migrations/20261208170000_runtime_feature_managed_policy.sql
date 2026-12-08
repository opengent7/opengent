-- +goose Up
-- Runtime 能力 managed_policy（D-131 Phase 3）：镜像预建 /etc/t3code/policy.json -> /run/opengent/t3code-policy.json，
-- 由 og-init 在启动 T3 前原子落盘只读 ManagedPolicy，agent 不可修改。
ALTER TABLE runtime_versions DROP CONSTRAINT runtime_versions_features_check;
ALTER TABLE runtime_versions ADD CONSTRAINT runtime_versions_features_check
    CHECK (features <@ ARRAY['trusted_issuer', 'mcp_assertion', 'acp:qwen-code', 'ide:code-server', 'agent-packages', 'managed_policy']::text[]);

-- +goose Down
UPDATE runtime_versions SET features = array_remove(features, 'managed_policy');
ALTER TABLE runtime_versions DROP CONSTRAINT runtime_versions_features_check;
ALTER TABLE runtime_versions ADD CONSTRAINT runtime_versions_features_check
    CHECK (features <@ ARRAY['trusted_issuer', 'mcp_assertion', 'acp:qwen-code', 'ide:code-server', 'agent-packages']::text[]);
