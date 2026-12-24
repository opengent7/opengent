-- +goose Up
ALTER TABLE tenant_sso_providers
    ADD COLUMN identity_revision text NOT NULL DEFAULT gen_random_uuid()::text;
ALTER TABLE oidc_login_states ADD COLUMN identity_revision text NOT NULL DEFAULT '';
ALTER TABLE oidc_email_verifications ADD COLUMN identity_revision text NOT NULL DEFAULT '';

-- Include legacy writers and changes back to a previous configuration.
-- +goose StatementBegin
CREATE FUNCTION rotate_sso_identity_revision() RETURNS trigger AS $$
BEGIN
    NEW.identity_revision := gen_random_uuid()::text;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd
CREATE TRIGGER sso_identity_revision BEFORE UPDATE ON tenant_sso_providers
    FOR EACH ROW WHEN (
        (OLD.protocol, OLD.issuer, OLD.client_id, OLD.groups_claim, OLD.org_id, OLD.agent_id, OLD.enabled)
        IS DISTINCT FROM
        (NEW.protocol, NEW.issuer, NEW.client_id, NEW.groups_claim, NEW.org_id, NEW.agent_id, NEW.enabled)
    ) EXECUTE FUNCTION rotate_sso_identity_revision();

-- +goose Down
DROP TRIGGER sso_identity_revision ON tenant_sso_providers;
DROP FUNCTION rotate_sso_identity_revision();
ALTER TABLE oidc_email_verifications DROP COLUMN identity_revision;
ALTER TABLE oidc_login_states DROP COLUMN identity_revision;
ALTER TABLE tenant_sso_providers DROP COLUMN identity_revision;
