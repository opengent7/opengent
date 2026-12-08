-- +goose Up
ALTER TABLE model_gateway_providers
    ADD COLUMN price_rate numeric(8,4) NOT NULL DEFAULT 1.0000
        CHECK (price_rate >= 0 AND price_rate <= 100),
    ADD COLUMN count_free boolean NOT NULL DEFAULT false;

ALTER TABLE model_catalog_entries
    ADD COLUMN price_source text NOT NULL DEFAULT 'manual'
        CHECK (price_source IN ('manual', 'catalog'));

-- +goose Down
ALTER TABLE model_catalog_entries
    DROP COLUMN IF EXISTS price_source;

ALTER TABLE model_gateway_providers
    DROP COLUMN IF EXISTS count_free,
    DROP COLUMN IF EXISTS price_rate;
