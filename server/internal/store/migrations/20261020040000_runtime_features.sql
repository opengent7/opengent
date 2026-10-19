-- +goose Up
-- Runtime 版本声明的可选能力（M5 R9）：trusted_issuer 表示镜像中的 T3 Runtime 接受平台签发的连接断言。
ALTER TABLE runtime_versions
    ADD COLUMN features text[] NOT NULL DEFAULT '{}'
        CHECK (features <@ ARRAY['trusted_issuer']::text[]);

-- +goose Down
ALTER TABLE runtime_versions DROP COLUMN features;
