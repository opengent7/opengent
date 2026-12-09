-- +goose Up
-- Wave 2D: Multi-Channel Alerting (Webhook / Slack / Feishu / DingTalk / Email) + Tenant Metadata-Level OTLP Exporters.

CREATE TABLE alert_channels (
    id           text PRIMARY KEY,
    tenant_id    text NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    name         text NOT NULL,
    channel_type text NOT NULL CHECK (channel_type IN ('webhook', 'slack', 'feishu', 'dingtalk', 'email')),
    enabled      boolean NOT NULL DEFAULT true,
    events       text[] NOT NULL DEFAULT '{}'::text[],
    config_enc   bytea NOT NULL,
    config_meta  jsonb NOT NULL DEFAULT '{}'::jsonb,
    created_by   text NOT NULL DEFAULT '',
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, name)
);

CREATE INDEX alert_channels_tenant_enabled_idx
    ON alert_channels (tenant_id, enabled);

ALTER TABLE alert_channels ENABLE ROW LEVEL SECURITY;
ALTER TABLE alert_channels FORCE ROW LEVEL SECURITY;
CREATE POLICY alert_channels_tenant_isolation ON alert_channels
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON alert_channels TO opengent_app;

CREATE TABLE alert_deliveries (
    id            text PRIMARY KEY,
    tenant_id     text NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    channel_id    text NOT NULL REFERENCES alert_channels(id) ON DELETE CASCADE,
    event_type    text NOT NULL,
    status        text NOT NULL CHECK (status IN ('pending', 'delivered', 'failed')),
    status_code   integer NOT NULL DEFAULT 0,
    error_class   text NOT NULL DEFAULT '',
    attempt_count integer NOT NULL DEFAULT 1,
    created_at    timestamptz NOT NULL DEFAULT now(),
    delivered_at  timestamptz
);

CREATE INDEX alert_deliveries_tenant_created_idx
    ON alert_deliveries (tenant_id, created_at DESC, id DESC);
CREATE INDEX alert_deliveries_channel_created_idx
    ON alert_deliveries (tenant_id, channel_id, created_at DESC);

ALTER TABLE alert_deliveries ENABLE ROW LEVEL SECURITY;
ALTER TABLE alert_deliveries FORCE ROW LEVEL SECURITY;
CREATE POLICY alert_deliveries_tenant_isolation ON alert_deliveries
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON alert_deliveries TO opengent_app;

CREATE TABLE tenant_otlp_exporters (
    id              text PRIMARY KEY,
    tenant_id       text NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    name            text NOT NULL,
    endpoint        text NOT NULL,
    protocol        text NOT NULL DEFAULT 'http/json' CHECK (protocol IN ('http/json')),
    enabled         boolean NOT NULL DEFAULT true,
    headers_enc     bytea,
    headers_meta    jsonb NOT NULL DEFAULT '[]'::jsonb,
    export_traces   boolean NOT NULL DEFAULT true,
    export_metrics  boolean NOT NULL DEFAULT true,
    include_bodies  boolean NOT NULL DEFAULT false,
    created_by      text NOT NULL DEFAULT '',
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, name)
);

CREATE INDEX tenant_otlp_exporters_tenant_enabled_idx
    ON tenant_otlp_exporters (tenant_id, enabled);

ALTER TABLE tenant_otlp_exporters ENABLE ROW LEVEL SECURITY;
ALTER TABLE tenant_otlp_exporters FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_otlp_exporters_tenant_isolation ON tenant_otlp_exporters
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON tenant_otlp_exporters TO opengent_app;

-- +goose Down
DROP TABLE IF EXISTS tenant_otlp_exporters;
DROP TABLE IF EXISTS alert_deliveries;
DROP TABLE IF EXISTS alert_channels;
