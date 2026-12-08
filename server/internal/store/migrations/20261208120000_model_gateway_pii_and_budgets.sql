-- +goose Up
ALTER TABLE model_route_groups
    ADD COLUMN pii_masking_override text NOT NULL DEFAULT 'inherit'
        CHECK (pii_masking_override IN ('inherit', 'force_on', 'bypass'));

ALTER TABLE model_virtual_keys
    ADD COLUMN budget_usd_daily numeric(12,4) CHECK (budget_usd_daily IS NULL OR budget_usd_daily > 0),
    ADD COLUMN budget_usd_monthly numeric(12,4) CHECK (budget_usd_monthly IS NULL OR budget_usd_monthly > 0),
    ADD COLUMN budget_tokens_daily bigint CHECK (budget_tokens_daily IS NULL OR budget_tokens_daily > 0),
    ADD COLUMN max_concurrency integer CHECK (max_concurrency IS NULL OR (max_concurrency > 0 AND max_concurrency <= 1000));

CREATE TABLE project_llm_budgets (
    project_id          text PRIMARY KEY,
    tenant_id           text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    budget_usd_daily    numeric(12,4) CHECK (budget_usd_daily IS NULL OR budget_usd_daily > 0),
    budget_usd_monthly  numeric(12,4) CHECK (budget_usd_monthly IS NULL OR budget_usd_monthly > 0),
    budget_tokens_daily bigint CHECK (budget_tokens_daily IS NULL OR budget_tokens_daily > 0),
    updated_by          text REFERENCES users (id) ON DELETE SET NULL,
    updated_at          timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT project_llm_budgets_project_tenant_fk
        FOREIGN KEY (tenant_id, project_id) REFERENCES projects (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX project_llm_budgets_tenant_idx ON project_llm_budgets (tenant_id);
CREATE INDEX project_llm_budgets_updated_by_idx ON project_llm_budgets (updated_by);

ALTER TABLE project_llm_budgets ENABLE ROW LEVEL SECURITY;
ALTER TABLE project_llm_budgets FORCE ROW LEVEL SECURITY;
CREATE POLICY project_llm_budgets_scope ON project_llm_budgets
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON project_llm_budgets TO opengent_app;

CREATE INDEX IF NOT EXISTS llm_usage_events_tenant_project_occurred_idx
    ON llm_usage_events (tenant_id, project_id, occurred_at DESC);
CREATE INDEX IF NOT EXISTS llm_usage_events_tenant_vkey_occurred_idx
    ON llm_usage_events (tenant_id, virtual_key_id, occurred_at DESC)
    WHERE virtual_key_id IS NOT NULL;

-- +goose Down
DROP INDEX IF EXISTS llm_usage_events_tenant_vkey_occurred_idx;
DROP INDEX IF EXISTS llm_usage_events_tenant_project_occurred_idx;
DROP TABLE IF EXISTS project_llm_budgets;

ALTER TABLE model_virtual_keys
    DROP COLUMN IF EXISTS max_concurrency,
    DROP COLUMN IF EXISTS budget_tokens_daily,
    DROP COLUMN IF EXISTS budget_usd_monthly,
    DROP COLUMN IF EXISTS budget_usd_daily;

ALTER TABLE model_route_groups
    DROP COLUMN IF EXISTS pii_masking_override;
