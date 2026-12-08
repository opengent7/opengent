-- +goose Up
-- P1-A: 原生 Auto-Group 自动编组标记与项目级 Agent 默认模型覆盖（全部列带前向兼容默认值）。
ALTER TABLE model_route_groups
    ADD COLUMN managed_mode text NOT NULL DEFAULT 'manual'
        CHECK (managed_mode IN ('manual', 'auto')),
    ADD COLUMN auto_model_key text NOT NULL DEFAULT '';

CREATE UNIQUE INDEX model_route_groups_tenant_auto_key
    ON model_route_groups (tenant_id, auto_model_key)
    WHERE managed_mode = 'auto' AND auto_model_key <> '';

ALTER TABLE projects
    ADD COLUMN model_gateway_defaults jsonb NOT NULL DEFAULT '{}'::jsonb;

-- +goose Down
ALTER TABLE projects DROP COLUMN model_gateway_defaults;
DROP INDEX model_route_groups_tenant_auto_key;
ALTER TABLE model_route_groups
    DROP COLUMN auto_model_key,
    DROP COLUMN managed_mode;
