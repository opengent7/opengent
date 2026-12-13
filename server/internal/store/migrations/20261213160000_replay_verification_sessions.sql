-- +goose Up
-- D-144 M1-T3: Metadata-only Replay verification session counters surviving T3 and Gateway restarts.
-- Strictly zero prompt/response body columns.

CREATE TABLE replay_verification_sessions (
    verification_run_id  text NOT NULL,
    instance_cert_id     text NOT NULL,
    tenant_id            text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    fixture_digest       text NOT NULL CHECK (fixture_digest ~ '^sha256:[0-9a-f]{64}$'),
    expected_steps       integer NOT NULL CHECK (expected_steps >= 0),
    consumed_steps       integer NOT NULL DEFAULT 0 CHECK (consumed_steps >= 0 AND consumed_steps <= expected_steps),
    duplicate_hits       integer NOT NULL DEFAULT 0 CHECK (duplicate_hits >= 0),
    unmatched_hits       integer NOT NULL DEFAULT 0 CHECK (unmatched_hits >= 0),
    fallback_attempts    integer NOT NULL DEFAULT 0 CHECK (fallback_attempts >= 0),
    t3_restarts_observed integer NOT NULL DEFAULT 0 CHECK (t3_restarts_observed >= 0),
    last_seq             integer NOT NULL DEFAULT -1,
    last_request_digest  text NOT NULL DEFAULT '',
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (verification_run_id, instance_cert_id)
);

CREATE INDEX replay_verification_sessions_tenant_run
    ON replay_verification_sessions (tenant_id, verification_run_id);

ALTER TABLE replay_verification_sessions ENABLE ROW LEVEL SECURITY;
ALTER TABLE replay_verification_sessions FORCE ROW LEVEL SECURITY;
CREATE POLICY replay_verification_sessions_scope ON replay_verification_sessions
    USING (app_platform_scope() OR tenant_id = app_tenant_id());

-- +goose Down
DROP TABLE replay_verification_sessions;
