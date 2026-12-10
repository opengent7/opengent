-- +goose Up
-- D-133 §3: remaining pure-metadata ledger fields (tenant-keyed HMAC session_hash,
-- /m/-only context segment raw byte counts, and content-routing rule ID + confidence enum).
ALTER TABLE llm_usage_events
    ADD COLUMN IF NOT EXISTS session_hash text,
    ADD COLUMN IF NOT EXISTS system_bytes bigint CHECK (system_bytes IS NULL OR system_bytes >= 0),
    ADD COLUMN IF NOT EXISTS tools_bytes bigint CHECK (tools_bytes IS NULL OR tools_bytes >= 0),
    ADD COLUMN IF NOT EXISTS messages_bytes bigint CHECK (messages_bytes IS NULL OR messages_bytes >= 0);

ALTER TABLE llm_attempts
    ADD COLUMN IF NOT EXISTS content_route_rule_id text NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS content_route_confidence text NOT NULL DEFAULT ''
        CHECK (content_route_confidence IN ('', 'exact_rule', 'high', 'medium', 'low', 'fallback'));

-- Gap 4: static security scan metadata for stdio MCP servers.
ALTER TABLE mcp_servers
    ADD COLUMN IF NOT EXISTS scan_status text NOT NULL DEFAULT 'pending'
        CHECK (scan_status IN ('pending', 'clean', 'warn', 'high')),
    ADD COLUMN IF NOT EXISTS scan_report jsonb NOT NULL DEFAULT '{}'::jsonb;

-- +goose Down
ALTER TABLE mcp_servers
    DROP COLUMN IF EXISTS scan_report,
    DROP COLUMN IF EXISTS scan_status;

ALTER TABLE llm_attempts
    DROP COLUMN IF EXISTS content_route_confidence,
    DROP COLUMN IF EXISTS content_route_rule_id;

ALTER TABLE llm_usage_events
    DROP COLUMN IF EXISTS messages_bytes,
    DROP COLUMN IF EXISTS tools_bytes,
    DROP COLUMN IF EXISTS system_bytes,
    DROP COLUMN IF EXISTS session_hash;
