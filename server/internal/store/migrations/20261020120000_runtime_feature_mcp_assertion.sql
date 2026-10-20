-- +goose Up
-- Runtime 能力 mcp_assertion（M6 M，D-073）：镜像中的 T3 能把平台签发的 MCP 连接断言兑换为 mcp-client 会话。
-- 列级 CHECK 由 PostgreSQL 自动命名为 runtime_versions_features_check。
ALTER TABLE runtime_versions DROP CONSTRAINT runtime_versions_features_check;
ALTER TABLE runtime_versions ADD CONSTRAINT runtime_versions_features_check
    CHECK (features <@ ARRAY['trusted_issuer', 'mcp_assertion']::text[]);

-- +goose Down
UPDATE runtime_versions SET features = array_remove(features, 'mcp_assertion');
ALTER TABLE runtime_versions DROP CONSTRAINT runtime_versions_features_check;
ALTER TABLE runtime_versions ADD CONSTRAINT runtime_versions_features_check
    CHECK (features <@ ARRAY['trusted_issuer']::text[]);
