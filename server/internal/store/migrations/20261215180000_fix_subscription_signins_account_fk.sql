-- +goose Up
-- Composite FOREIGN KEY (tenant_id, account_id) ON DELETE SET NULL attempts to NULL out
-- tenant_id (NOT NULL) when deleting an account referenced by a completed sign-in row,
-- causing SQLSTATE 23502. Restrict ON DELETE SET NULL to (account_id) only (PG 15+).
ALTER TABLE model_gateway_subscription_signins
    DROP CONSTRAINT IF EXISTS model_gateway_subscription_signins_tenant_id_account_id_fkey,
    ADD CONSTRAINT model_gateway_subscription_signins_tenant_id_account_id_fkey
        FOREIGN KEY (tenant_id, account_id)
        REFERENCES model_gateway_accounts (tenant_id, id)
        ON DELETE SET NULL (account_id);

-- +goose Down
ALTER TABLE model_gateway_subscription_signins
    DROP CONSTRAINT IF EXISTS model_gateway_subscription_signins_tenant_id_account_id_fkey,
    ADD CONSTRAINT model_gateway_subscription_signins_tenant_id_account_id_fkey
        FOREIGN KEY (tenant_id, account_id)
        REFERENCES model_gateway_accounts (tenant_id, id)
        ON DELETE SET NULL;
