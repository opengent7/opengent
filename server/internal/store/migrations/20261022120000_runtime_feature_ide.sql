-- +goose Up
-- M6 C17：IDE 联动。Runtime 能力 ide:code-server：镜像带有固定版本的 code-server，所有者可以经端口预览在浏览器中打开 IDE。
ALTER TABLE runtime_versions DROP CONSTRAINT runtime_versions_features_check;
ALTER TABLE runtime_versions ADD CONSTRAINT runtime_versions_features_check
    CHECK (features <@ ARRAY['trusted_issuer', 'mcp_assertion', 'acp:qwen-code', 'ide:code-server']::text[]);

-- +goose Down
UPDATE runtime_versions SET features = array_remove(features, 'ide:code-server');
ALTER TABLE runtime_versions DROP CONSTRAINT runtime_versions_features_check;
ALTER TABLE runtime_versions ADD CONSTRAINT runtime_versions_features_check
    CHECK (features <@ ARRAY['trusted_issuer', 'mcp_assertion', 'acp:qwen-code']::text[]);
