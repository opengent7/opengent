-- +goose Up
-- 模型供应商的凭据使用方式（需求文档 §6.5，D-057；M2 V4）：substitute 实例内只有占位凭据、经 Gateway 代换；direct 把 Key
-- 注入实例（兼容选项）。已有供应商默认改为代换。
ALTER TABLE model_providers ADD COLUMN credential_mode text NOT NULL DEFAULT 'substitute'
    CHECK (credential_mode IN ('substitute', 'direct'));

-- +goose Down
ALTER TABLE model_providers DROP COLUMN credential_mode;
