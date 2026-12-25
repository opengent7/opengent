-- +goose Up
ALTER TABLE runtime_versions DROP CONSTRAINT runtime_versions_features_check;
ALTER TABLE runtime_versions ADD CONSTRAINT runtime_versions_features_check
    CHECK (features <@ ARRAY['trusted_issuer', 'mcp_assertion', 'acp:qwen-code', 'ide:code-server', 'agent-packages', 'managed_policy',
        'run_verify', 'hermetic_egress', 'pre_pr_gate', 'provider_hot_reload']::text[]);

-- +goose Down
ALTER TABLE runtime_versions DROP CONSTRAINT runtime_versions_features_check;
ALTER TABLE runtime_versions ADD CONSTRAINT runtime_versions_features_check
    CHECK (features <@ ARRAY['trusted_issuer', 'mcp_assertion', 'acp:qwen-code', 'ide:code-server', 'agent-packages', 'managed_policy']::text[]);
