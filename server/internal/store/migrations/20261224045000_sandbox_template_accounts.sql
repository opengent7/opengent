-- +goose Up
SELECT set_config('app.platform_scope', 'on', true);
ALTER TABLE target_sandbox_configs ADD COLUMN credential_revision bigint NOT NULL DEFAULT 0;
-- An older configuration has no history of which revision last replaced the credential.
UPDATE target_sandbox_configs SET credential_revision = configuration_revision;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION bump_sandbox_configuration_revision() RETURNS trigger AS $$
BEGIN
    NEW.configuration_revision := OLD.configuration_revision + 1;
    IF NEW.credential_enc IS DISTINCT FROM OLD.credential_enc
        OR (NEW.driver, NEW.hosting, NEW.endpoint, NEW.sandbox_url)
            IS DISTINCT FROM (OLD.driver, OLD.hosting, OLD.endpoint, OLD.sandbox_url) THEN
        NEW.credential_revision := NEW.configuration_revision;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

ALTER TABLE sandbox_templates ADD COLUMN resource_account text NOT NULL DEFAULT '';
-- Only existing VCR proofs already bind a verified team, project, repository and digest.
UPDATE sandbox_templates t SET resource_account = t.resource_id
FROM target_sandbox_configs c
WHERE c.target_id = t.target_id AND c.tenant_id = t.tenant_id AND c.driver = 'vercel'
  AND t.resource_id <> '' AND t.resource_scope IS NOT NULL;

-- +goose Down
SELECT set_config('app.platform_scope', 'on', true);
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM sandbox_templates WHERE resource_account <> '' AND resource_account <> resource_id) THEN
        RAISE EXCEPTION 'Sandbox templates still require their account proofs';
    END IF;
END $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION bump_sandbox_configuration_revision() RETURNS trigger AS $$
BEGIN
    NEW.configuration_revision := OLD.configuration_revision + 1;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd
ALTER TABLE sandbox_templates DROP COLUMN resource_account;
ALTER TABLE target_sandbox_configs DROP COLUMN credential_revision;
