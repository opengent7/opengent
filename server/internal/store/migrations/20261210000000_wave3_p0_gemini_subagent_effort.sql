-- +goose Up
-- Wave 3 P0 (Magpie parity):
-- 1. Subagent reasoning effort (Claude Code frontmatter effort / Codex model_reasoning_effort).
-- 2. Native Google Gemini protocol ('gemini'), per-protocol gemini_base_url, and x-goog-api-key auth header.
-- All changes are additive / widened CHECK constraints, forward-compatible with the previous server release.

ALTER TABLE subagents
    ADD COLUMN IF NOT EXISTS effort text NOT NULL DEFAULT ''
        CHECK (effort IN ('', 'low', 'medium', 'high', 'xhigh', 'max'));

ALTER TABLE model_gateway_providers
    ADD COLUMN IF NOT EXISTS gemini_base_url text NOT NULL DEFAULT '',
    DROP CONSTRAINT IF EXISTS model_gateway_providers_base_api_check,
    ADD CONSTRAINT model_gateway_providers_base_api_check
        CHECK (base_api IN ('', 'chat', 'responses', 'anthropic', 'gemini')),
    DROP CONSTRAINT IF EXISTS model_gateway_providers_auth_header_check,
    ADD CONSTRAINT model_gateway_providers_auth_header_check
        CHECK (auth_header IN ('', 'x-api-key', 'bearer', 'api-key', 'both', 'x-goog-api-key'));

ALTER TABLE model_catalog_entries
    DROP CONSTRAINT IF EXISTS model_catalog_entries_protocols_check,
    ADD CONSTRAINT model_catalog_entries_protocols_check
        CHECK (cardinality(protocols) > 0 AND protocols <@ ARRAY['anthropic', 'chat', 'responses', 'gemini']::text[]);

ALTER TABLE model_route_members
    DROP CONSTRAINT IF EXISTS model_route_members_protocol_check,
    ADD CONSTRAINT model_route_members_protocol_check
        CHECK (protocol IN ('anthropic', 'chat', 'responses', 'gemini'));

ALTER TABLE llm_usage_events
    DROP CONSTRAINT IF EXISTS llm_usage_events_client_protocol_check,
    ADD CONSTRAINT llm_usage_events_client_protocol_check
        CHECK (client_protocol IN ('anthropic', 'responses', 'chat', 'gemini'));

ALTER TABLE tenant_providers
    DROP CONSTRAINT IF EXISTS tenant_providers_protocol_check,
    ADD CONSTRAINT tenant_providers_protocol_check
        CHECK (route_protocol_override IN ('', 'anthropic', 'responses', 'chat', 'gemini'));

-- +goose Down
SELECT set_config('app.platform_scope', 'on', true);
UPDATE tenant_providers SET route_protocol_override = '' WHERE route_protocol_override = 'gemini';
UPDATE model_gateway_providers SET base_api = '' WHERE base_api = 'gemini';
UPDATE model_gateway_providers SET auth_header = '' WHERE auth_header = 'x-goog-api-key';
UPDATE model_catalog_entries
SET protocols = CASE
    WHEN cardinality(array_remove(protocols, 'gemini')) > 0 THEN array_remove(protocols, 'gemini')
    ELSE ARRAY['chat']::text[]
END
WHERE 'gemini' = ANY(protocols);
DELETE FROM model_route_members WHERE protocol = 'gemini';
UPDATE llm_usage_events SET client_protocol = NULL WHERE client_protocol = 'gemini';
SELECT set_config('app.platform_scope', '', true);

ALTER TABLE tenant_providers
    DROP CONSTRAINT IF EXISTS tenant_providers_protocol_check,
    ADD CONSTRAINT tenant_providers_protocol_check
        CHECK (route_protocol_override IN ('', 'anthropic', 'responses', 'chat'));

ALTER TABLE llm_usage_events
    DROP CONSTRAINT IF EXISTS llm_usage_events_client_protocol_check,
    ADD CONSTRAINT llm_usage_events_client_protocol_check
        CHECK (client_protocol IN ('anthropic', 'responses', 'chat'));

ALTER TABLE model_route_members
    DROP CONSTRAINT IF EXISTS model_route_members_protocol_check,
    ADD CONSTRAINT model_route_members_protocol_check
        CHECK (protocol IN ('anthropic', 'chat', 'responses'));

ALTER TABLE model_catalog_entries
    DROP CONSTRAINT IF EXISTS model_catalog_entries_protocols_check,
    ADD CONSTRAINT model_catalog_entries_protocols_check
        CHECK (cardinality(protocols) > 0 AND protocols <@ ARRAY['anthropic', 'chat', 'responses']::text[]);

ALTER TABLE model_gateway_providers
    DROP COLUMN IF EXISTS gemini_base_url,
    DROP CONSTRAINT IF EXISTS model_gateway_providers_auth_header_check,
    ADD CONSTRAINT model_gateway_providers_auth_header_check
        CHECK (auth_header IN ('', 'x-api-key', 'bearer', 'api-key', 'both')),
    DROP CONSTRAINT IF EXISTS model_gateway_providers_base_api_check,
    ADD CONSTRAINT model_gateway_providers_base_api_check
        CHECK (base_api IN ('', 'chat', 'responses', 'anthropic'));

ALTER TABLE subagents
    DROP COLUMN IF EXISTS effort;
