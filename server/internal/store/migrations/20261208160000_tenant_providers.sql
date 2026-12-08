-- +goose Up
CREATE TABLE tenant_providers (
    tenant_id               text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    driver                  text NOT NULL,
    acp_key                 text NOT NULL DEFAULT '',
    enabled                 boolean NOT NULL,
    route_protocol_override text NOT NULL DEFAULT '',
    default_model           text NOT NULL DEFAULT '',
    config_overrides        jsonb NOT NULL DEFAULT '{}'::jsonb,
    updated_by              text REFERENCES users (id) ON DELETE SET NULL,
    updated_at              timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, driver, acp_key),
    CONSTRAINT tenant_providers_acp_key_check
        CHECK ((driver = 'acpRegistry' AND acp_key <> '') OR (driver <> 'acpRegistry' AND acp_key = '')),
    CONSTRAINT tenant_providers_protocol_check
        CHECK (route_protocol_override IN ('', 'anthropic', 'responses', 'chat'))
);

CREATE INDEX tenant_providers_updated_by_idx ON tenant_providers (updated_by);

ALTER TABLE tenant_providers ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenant_providers FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_providers_scope ON tenant_providers
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON tenant_providers TO opengent_app;

-- +goose Down
DROP TABLE IF EXISTS tenant_providers;
