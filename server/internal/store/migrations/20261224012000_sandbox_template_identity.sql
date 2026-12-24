-- +goose Up
-- Leave legacy registrations unverified. A name alone cannot authorize a remote delete.
ALTER TABLE sandbox_templates
    ADD COLUMN resource_id text NOT NULL DEFAULT '',
    ADD COLUMN resource_scope bytea,
    ADD COLUMN registered_revision bigint NOT NULL DEFAULT 0,
    ADD COLUMN build_id text NOT NULL DEFAULT '',
    ADD COLUMN build_start_until timestamptz,
    ADD CONSTRAINT sandbox_template_identity CHECK (
        resource_id = '' OR (resource_scope IS NOT NULL AND octet_length(resource_scope) = 32)
    );

-- +goose Down
SELECT set_config('app.platform_scope', 'on', true);
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM sandbox_templates WHERE resource_id <> '') THEN
        RAISE EXCEPTION 'Sandbox templates still require their ownership proofs';
    END IF;
END $$;
-- +goose StatementEnd
ALTER TABLE sandbox_templates
    DROP COLUMN build_start_until,
    DROP COLUMN build_id,
    DROP COLUMN registered_revision,
    DROP COLUMN resource_scope,
    DROP COLUMN resource_id;
