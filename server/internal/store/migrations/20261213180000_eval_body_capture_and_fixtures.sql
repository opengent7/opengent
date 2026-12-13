-- +goose Up
-- D-144 M4: Eval 3-level encrypted body capture table (with LLM-as-judge rationale & same-tx purge)
-- and tenant-private recorded fixture pipeline (structurally rejecting interactive member session recording).

CREATE TABLE eval_trial_payloads (
    id                        text PRIMARY KEY,
    tenant_id                 text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    suite_id                  text NOT NULL,
    run_id                    text NOT NULL,
    trial_id                  text NOT NULL,
    request_id                text NOT NULL CHECK (request_id <> ''),
    encrypted_request_body    bytea NOT NULL DEFAULT ''::bytea,
    encrypted_response_body   bytea NOT NULL DEFAULT ''::bytea,
    encrypted_judge_rationale bytea NOT NULL DEFAULT ''::bytea,
    judge_score               double precision,
    truncated                 boolean NOT NULL DEFAULT false,
    occurred_at               timestamptz NOT NULL DEFAULT now(),
    expires_at                timestamptz NOT NULL,
    created_at                timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    CONSTRAINT eval_trial_payloads_suite_fk
        FOREIGN KEY (tenant_id, suite_id) REFERENCES eval_suites (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT eval_trial_payloads_trial_fk
        FOREIGN KEY (tenant_id, trial_id) REFERENCES eval_trials (tenant_id, id) ON DELETE CASCADE
);

CREATE INDEX eval_trial_payloads_tenant_suite
    ON eval_trial_payloads (tenant_id, suite_id, occurred_at DESC);
CREATE INDEX eval_trial_payloads_tenant_trial
    ON eval_trial_payloads (tenant_id, trial_id, occurred_at ASC);
CREATE INDEX eval_trial_payloads_expires
    ON eval_trial_payloads (expires_at);

ALTER TABLE eval_trial_payloads ENABLE ROW LEVEL SECURITY;
ALTER TABLE eval_trial_payloads FORCE ROW LEVEL SECURITY;
CREATE POLICY eval_trial_payloads_scope ON eval_trial_payloads
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON eval_trial_payloads TO opengent_app;

CREATE TABLE eval_recorded_fixtures (
    id                   text PRIMARY KEY,
    tenant_id            text NOT NULL REFERENCES tenants (id) ON DELETE CASCADE,
    suite_id             text NOT NULL,
    source_trial_id      text NOT NULL,
    source_kind          text NOT NULL DEFAULT 'eval_trial' CHECK (source_kind = 'eval_trial'),
    name                 text NOT NULL CHECK (name <> ''),
    secret_scan_status   text NOT NULL DEFAULT 'pending' CHECK (secret_scan_status IN ('pending', 'clean', 'blocked')),
    secret_scan_findings jsonb NOT NULL DEFAULT '[]'::jsonb,
    approved_by          text NOT NULL DEFAULT '',
    approved_at          timestamptz,
    fixture_digest       text NOT NULL DEFAULT '',
    encrypted_fixture    bytea NOT NULL DEFAULT ''::bytea,
    created_by           text NOT NULL DEFAULT '',
    created_at           timestamptz NOT NULL DEFAULT now(),
    updated_at           timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    CONSTRAINT eval_recorded_fixtures_suite_fk
        FOREIGN KEY (tenant_id, suite_id) REFERENCES eval_suites (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT eval_recorded_fixtures_trial_fk
        FOREIGN KEY (tenant_id, source_trial_id) REFERENCES eval_trials (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT eval_recorded_fixtures_approved_requires_clean_check
        CHECK (approved_at IS NULL OR (secret_scan_status = 'clean' AND approved_by <> '' AND fixture_digest <> ''))
);

CREATE INDEX eval_recorded_fixtures_tenant_suite
    ON eval_recorded_fixtures (tenant_id, suite_id, created_at DESC);

ALTER TABLE eval_recorded_fixtures ENABLE ROW LEVEL SECURITY;
ALTER TABLE eval_recorded_fixtures FORCE ROW LEVEL SECURITY;
CREATE POLICY eval_recorded_fixtures_scope ON eval_recorded_fixtures
    USING (app_platform_scope() OR tenant_id = app_tenant_id());
GRANT SELECT, INSERT, UPDATE, DELETE ON eval_recorded_fixtures TO opengent_app;

-- +goose Down
DROP TABLE eval_recorded_fixtures;
DROP TABLE eval_trial_payloads;
